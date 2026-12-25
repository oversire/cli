// Package backup makes copies of the main database and of the files of the tickets in a folder, checks them, and
// puts one back.
//
// The folder holds one folder for each copy, with the database and a manifest, and one folder "files" with the bytes
// that all copies share.
package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

const (
	dbName       = "core.db"
	manifestName = "manifest.json"
	filesDir     = "files"
	nameLayout   = "2006-01-02T15-04-05"
	tmpSuffix    = ".tmp"

	daily  = 24 * time.Hour
	weekly = 7 * daily
	// stale is the age of the last good copy that is a problem.
	stale = 2 * daily
	// keepWeeks is the count of weeks that keep their newest copy.
	keepWeeks   = 8
	defaultDays = 14
	// answerTime is the limit of the first look at the folder. macOS can hold a call on an external disk while a
	// privacy question waits on the screen.
	answerTime = 10 * time.Second
	// spare is the free space that the disk keeps after a copy.
	spare = 100 << 20
)

var (
	ErrNoFolder = errors.New("backup: no folder is set. Set one: oversire backup folder PATH")
	ErrAway     = errors.New("backup: the folder is not there")
	ErrNoCopy   = errors.New("backup: there is no copy with this name")
)

// Options is what a Backup needs. Restore needs no DB. The other calls need no Schema.
type Options struct {
	DB *store.DB // core.db
	// Files is the folder of the bytes of the tickets: <2 hex>/<sha256>.
	Files string
	// State is the file that keeps the result of the last run. It is in the data folder, next to core.db.
	State            string
	Machine, Version string
	Folder           func() string // "": no backup
	KeepDays         func() int
	// Counts gives the count of the rows of a copy by table.
	Counts func(ctx context.Context, path string) (map[string]int, error)
	// Schema gives the count of the schema steps of each owner that this program knows.
	Schema func(ctx context.Context) (map[string]int, error)
	Now    func() time.Time
}

// Backup makes and reads the copies of one data folder.
type Backup struct {
	o  Options
	mu sync.Mutex // one run at a time
}

func New(o Options) *Backup { return &Backup{o: o} }

// Report is one copy.
type Report struct {
	Name    string         `json:"name"`
	At      time.Time      `json:"at"`
	Version string         `json:"version,omitempty"`
	Machine string         `json:"machine,omitempty"`
	Counts  map[string]int `json:"counts,omitempty"`
	Files   int            `json:"files"`
	Bytes   int64          `json:"bytes"`
	Problem string         `json:"problem,omitempty"` // why the manifest does not read
	Aside   string         `json:"aside,omitempty"`   // where Restore put the database from before
}

type manifest struct {
	Report
	Schema map[string]int `json:"schema"`
	Stored []stored       `json:"stored"`
}

type stored struct {
	SHA  string `json:"sha256"`
	Size int64  `json:"size"`
}

// state is the file at Options.State.
type state struct {
	Folder   string    `json:"folder"`
	Name     string    `json:"name,omitempty"` // the last good copy
	Good     time.Time `json:"good,omitzero"`
	Hashed   time.Time `json:"hashed,omitzero"` // the last time that each hash was computed again
	Fault    string    `json:"fault,omitempty"`
	SameDisk bool      `json:"sameDisk,omitempty"`
}

// Status is the state of the backup of the present folder.
type Status struct {
	Folder   string
	LastName string
	LastGood time.Time
	Fault    string
	SameDisk bool // the folder is on the disk of the data
}

// Problem gives what a person must do, or "". items tells if the tickets have an item.
func (s Status) Problem(now time.Time, items bool) string {
	switch {
	case s.Folder == "" && items:
		return "The tickets have no backup. Set a folder on another disk: oversire backup folder PATH"
	case s.Folder == "":
	case s.Fault != "":
		return "The backup failed: " + s.Fault
	case !s.LastGood.IsZero() && now.Sub(s.LastGood) > stale:
		return "The last good backup is more than 48 hours old."
	case s.SameDisk:
		return "The backup folder is on the disk of the data. Set a folder on another disk."
	}
	return ""
}

// Status reads the result of the last run. It does not touch the folder.
func (b *Backup) Status() Status {
	s := b.load(b.o.Folder())
	return Status{Folder: s.Folder, LastName: s.Name, LastGood: s.Good, Fault: s.Fault, SameDisk: s.SameDisk}
}

// Daily makes a copy when the last good copy is older than a day, or when the last run failed. Without a folder it
// does nothing.
func (b *Backup) Daily(ctx context.Context) error {
	s := b.load(b.o.Folder())
	if s.Folder == "" || s.Fault == "" && b.o.Now().Sub(s.Good) < daily {
		return nil
	}
	_, err := b.Run(event.WithActor(ctx, event.Actor{Type: "system", Name: "backup", Via: "daemon"}))
	return err
}

// Run makes one copy, checks it and removes the copies that are too old. A failed run keeps the older copies.
func (b *Backup) Run(ctx context.Context) (Report, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.load(b.o.Folder())
	if s.Folder == "" {
		return Report{}, ErrNoFolder
	}
	r, err := b.copy(ctx, &s)
	if err != nil {
		return r, b.failed(ctx, s, r.Name, err)
	}
	s.Name, s.Good, s.Fault = r.Name, r.At, ""
	if err := b.save(s); err != nil {
		return r, err
	}
	if err := b.emit(ctx, done{Name: r.Name, Items: r.Counts["items"], Files: r.Files, Bytes: r.Bytes},
		"oversire:backup:"+r.Name, r.Name); err != nil {
		return r, err
	}
	if err := b.prune(s.Folder); err != nil {
		slog.WarnContext(ctx, "backup: remove the old copies", "err", err)
	}
	return r, nil
}

// failed keeps the fault, and writes a row when it is a new one. It gives err.
func (b *Backup) failed(ctx context.Context, s state, name string, err error) error {
	if ctx.Err() != nil { // the daemon stops: it is no fault of the backup
		return err
	}
	fault := err.Error()
	before := s.Fault
	s.Fault = fault
	errs := []error{err, b.save(s)}
	if fault != before {
		id := "oversire:backup-failed:" + strconv.FormatInt(b.o.Now().UnixMilli(), 10)
		errs = append(errs, b.emit(ctx, failed{Name: name, Fault: fault}, id, fault))
	}
	return errors.Join(errs...)
}

type done struct {
	Name  string `json:"name"`
	Items int    `json:"items"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
}

func (done) Kind() string { return "backup.done" }

type failed struct {
	Name  string `json:"name,omitempty"`
	Fault string `json:"fault"`
}

func (failed) Kind() string { return "backup.failed" }

func (b *Backup) emit(ctx context.Context, k event.Kind, id, summary string) error {
	err := b.o.DB.Tx(ctx, func(tx *store.Tx) error {
		return event.Emit(tx, k, event.Subject{ID: id, Machine: b.o.Machine, Summary: summary, At: b.o.Now()})
	})
	if err != nil {
		return fmt.Errorf("backup: write the event: %w", err)
	}
	return nil
}

// copy writes a copy under a temporary name, checks it and renames it.
func (b *Backup) copy(ctx context.Context, s *state) (r Report, err error) {
	if err := reach(ctx, s.Folder); err != nil {
		return r, err
	}
	s.SameDisk = sameDisk(s.Folder, filepath.Dir(b.o.State))
	files, err := b.source()
	if err != nil {
		return r, err
	}
	if err := b.space(s.Folder, files); err != nil {
		return r, err
	}
	at := b.o.Now().UTC()
	r = Report{Name: freeName(s.Folder, at), At: at, Version: b.o.Version, Machine: b.o.Machine, Files: len(files)}
	tmp := filepath.Join(s.Folder, r.Name+tmpSuffix)
	// Mkdir and not MkdirAll: a folder of a disk that went away is not made on the system disk.
	if err := errors.Join(os.RemoveAll(tmp), os.Mkdir(tmp, 0o700)); err != nil {
		return r, fmt.Errorf("backup: the folder is not writable: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(tmp))
		}
	}()
	m, err := b.fill(ctx, s.Folder, tmp, r, files)
	if err != nil {
		return r, err
	}
	if err := b.inspect(ctx, s, tmp, m); err != nil {
		return m.Report, fmt.Errorf("backup: the check of the new copy failed: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(s.Folder, r.Name)); err != nil {
		return m.Report, fmt.Errorf("backup: rename the copy: %w", err)
	}
	return m.Report, nil
}

// fill writes the database, the new files and the manifest of the copy r into dir.
func (b *Backup) fill(ctx context.Context, folder, dir string, r Report, files []stored) (manifest, error) {
	m := manifest{Report: r, Stored: files}
	path := filepath.Join(dir, dbName)
	if err := b.o.DB.Backup(ctx, path); err != nil {
		return m, err
	}
	if err := syncFile(path); err != nil {
		return m, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return m, err
	}
	m.Bytes = info.Size()
	for _, f := range files {
		m.Bytes += f.Size
		if err := copyBytes(filepath.Join(folder, filesDir), b.o.Files, f); err != nil {
			return m, err
		}
	}
	if m.Counts, err = b.o.Counts(ctx, path); err != nil {
		return m, err
	}
	if m.Schema, err = Schema(ctx, path); err != nil {
		return m, err
	}
	return m, writeJSON(filepath.Join(dir, manifestName), m)
}

// source gives the files of the tickets, sorted by hash.
func (b *Backup) source() ([]stored, error) {
	var out []stored
	err := walkFiles(b.o.Files, func(_ string, sha string, size int64) error {
		out = append(out, stored{SHA: sha, Size: size})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("backup: read the files of the tickets: %w", err)
	}
	return out, nil
}

// walkFiles calls fn for each file <2 hex>/<sha256> below dir. A dir that is not there has no file.
func walkFiles(dir string, fn func(path, sha string, size int64) error) error {
	hash := regexp.MustCompile(`^[0-9a-f]{64}$`)
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !hash.MatchString(d.Name()) || filepath.Base(filepath.Dir(path)) != d.Name()[:2] {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return fn(path, d.Name(), info.Size())
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// space tells if the disk of folder can take the database and the files that it does not have.
func (b *Backup) space(folder string, files []stored) error {
	info, err := os.Stat(filepath.Join(filepath.Dir(b.o.State), dbName))
	if err != nil {
		return fmt.Errorf("backup: the database: %w", err)
	}
	need := uint64(info.Size()) + spare
	for _, f := range files {
		if _, err := os.Stat(bytesPath(filepath.Join(folder, filesDir), f.SHA)); err != nil {
			need += uint64(f.Size)
		}
	}
	free, err := store.Free(folder)
	if err != nil {
		return err
	}
	if free < need {
		return fmt.Errorf("backup: the disk is full: it needs %d MB and has %d MB", need>>20, free>>20)
	}
	return nil
}

func bytesPath(dir, sha string) string { return filepath.Join(dir, sha[:2], sha) }

// copyBytes copies the file f from the folder from to the folder to, when to does not have it.
func copyBytes(to, from string, f stored) error {
	target := bytesPath(to, f.SHA)
	if info, err := os.Stat(target); err == nil && info.Size() == f.Size {
		return nil
	}
	for _, dir := range []string{to, filepath.Dir(target)} {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("backup: the folder is not writable: %w", err)
		}
	}
	sum, err := copyFile(target, bytesPath(from, f.SHA))
	if err != nil {
		return fmt.Errorf("backup: copy the file %s: %w", f.SHA, err)
	}
	if sum != f.SHA {
		return errors.Join(fmt.Errorf("backup: the file %s is damaged at its source", f.SHA), os.Remove(target))
	}
	return nil
}

// copyFile writes the bytes of from to a temporary file, syncs it and renames it to to. It gives the hash.
func copyFile(to, from string) (sum string, err error) {
	in, err := os.Open(from)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.OpenFile(to+tmpSuffix, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(to+tmpSuffix))
		}
	}()
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h), in)
	if err := errors.Join(err, out.Sync(), out.Close()); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), os.Rename(to+tmpSuffix, to)
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// writeJSON replaces the file at path.
func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+tmpSuffix, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return errors.Join(syncFile(path+tmpSuffix), os.Rename(path+tmpSuffix, path))
}

// load gives the state of folder. The state of another folder does not count.
func (b *Backup) load(folder string) state {
	var s state
	data, err := os.ReadFile(b.o.State)
	if err == nil && json.Unmarshal(data, &s) == nil && s.Folder == folder {
		return s
	}
	return state{Folder: folder}
}

func (b *Backup) save(s state) error {
	if err := writeJSON(b.o.State, s); err != nil {
		return fmt.Errorf("backup: keep the result: %w", err)
	}
	return nil
}

// reach looks for the folder. It never makes it: the disk can be away, and a folder with its name would then fill
// the system disk.
func reach(ctx context.Context, folder string) error {
	if !filepath.IsAbs(folder) {
		return fmt.Errorf("%w: give a full path, not %s", ErrAway, folder)
	}
	found := make(chan error, 1)
	go func() {
		info, err := os.Stat(folder)
		if err == nil && !info.IsDir() {
			err = fs.ErrNotExist
		}
		found <- err
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(answerTime):
		return errors.New("backup: the folder does not answer. A privacy question can wait on the screen of this machine")
	case err := <-found:
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %s", ErrAway, folder)
		}
		if err != nil {
			return fmt.Errorf("backup: the folder does not open: %w", err)
		}
		return nil
	}
}

// Check looks at the copy name, or at the newest one with "": the integrity of the database, the counts and the
// files. Once a week it computes each hash again.
func (b *Backup) Check(ctx context.Context, name string) (Report, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.load(b.o.Folder())
	m, err := b.open(ctx, s.Folder, name)
	if err != nil {
		return m.Report, err
	}
	if err := b.inspect(ctx, &s, filepath.Join(s.Folder, m.Name), m); err != nil {
		return m.Report, b.failed(ctx, s, m.Name, fmt.Errorf("backup: the check of the copy %s failed: %w", m.Name, err))
	}
	return m.Report, b.save(s)
}

// open reads the manifest of the copy name of folder, or of the newest one with "".
func (b *Backup) open(ctx context.Context, folder, name string) (manifest, error) {
	var m manifest
	if folder == "" {
		return m, ErrNoFolder
	}
	if err := reach(ctx, folder); err != nil {
		return m, err
	}
	names, err := copies(folder)
	if err != nil {
		return m, err
	}
	if name == "" && len(names) > 0 {
		name = names[0]
	}
	if !slices.Contains(names, name) {
		return m, ErrNoCopy
	}
	return readManifest(folder, name)
}

func readManifest(folder, name string) (manifest, error) {
	m := manifest{Report: Report{Name: name}}
	data, err := os.ReadFile(filepath.Join(folder, name, manifestName))
	if err == nil {
		err = json.Unmarshal(data, &m)
	}
	if err != nil {
		return m, fmt.Errorf("backup: the manifest of %s: %w", name, err)
	}
	return m, nil
}

// inspect compares the copy in dir with its manifest. A week after the last time it computes each hash again. A
// damaged file goes away, so the next run copies it again.
func (b *Backup) inspect(ctx context.Context, s *state, dir string, m manifest) error {
	path := filepath.Join(dir, dbName)
	if err := integrity(ctx, path); err != nil {
		return fmt.Errorf("the database is damaged: %w", err)
	}
	counts, err := b.o.Counts(ctx, path)
	if err != nil {
		return fmt.Errorf("the database does not read: %w", err)
	}
	if !maps.Equal(counts, m.Counts) {
		return fmt.Errorf("the counts differ: the database has %v and the manifest has %v", counts, m.Counts)
	}
	full := b.o.Now().Sub(s.Hashed) >= weekly
	if err := checkFiles(filepath.Join(filepath.Dir(dir), filesDir), m.Stored, full); err != nil {
		return err
	}
	if full {
		s.Hashed = b.o.Now()
	}
	return nil
}

func checkFiles(dir string, files []stored, hash bool) error {
	for _, f := range files {
		path := bytesPath(dir, f.SHA)
		info, err := os.Stat(path)
		if err != nil || info.Size() != f.Size {
			return fmt.Errorf("the file %s is lost or cut", f.SHA)
		}
		if !hash {
			continue
		}
		sum, err := sumOf(path)
		if err != nil {
			return fmt.Errorf("the file %s does not read: %w", f.SHA, err)
		}
		if sum != f.SHA {
			return errors.Join(fmt.Errorf("the file %s is damaged", f.SHA), os.Remove(path))
		}
	}
	return nil
}

func sumOf(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// readOnly opens a copy and makes no file next to it.
func readOnly(path string) (*sql.DB, error) {
	return sql.Open("sqlite", "file:"+path+"?mode=ro&immutable=1")
}

func integrity(ctx context.Context, path string) error {
	db, err := readOnly(path)
	if err != nil {
		return err
	}
	defer db.Close()
	var answer string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&answer); err != nil {
		return err
	}
	if answer != "ok" {
		return errors.New(answer)
	}
	return nil
}

// Schema gives the count of the schema steps of each owner in the database at path.
func Schema(ctx context.Context, path string) (map[string]int, error) {
	db, err := readOnly(path)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "SELECT owner, COUNT(*) FROM schema_steps GROUP BY owner")
	if err != nil {
		return nil, fmt.Errorf("backup: the schema: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var owner string
		var n int
		if err := rows.Scan(&owner, &n); err != nil {
			return nil, fmt.Errorf("backup: the schema: %w", err)
		}
		out[owner] = n
	}
	return out, rows.Err()
}

// copies gives the names of the copies of folder, the newest first.
func copies(folder string) ([]string, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, fmt.Errorf("backup: read the folder: %w", err)
	}
	var out []string
	for _, e := range entries {
		if _, ok := timeOf(e.Name()); ok && e.IsDir() {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out, nil
}

// timeOf reads the name of a copy. A second copy of one second has a number after the time.
func timeOf(name string) (time.Time, bool) {
	m := regexp.MustCompile(`^(\d{4}-\d\d-\d\dT\d\d-\d\d-\d\d)(-\d)?$`).FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	at, err := time.Parse(nameLayout, m[1])
	return at, err == nil
}

func freeName(folder string, at time.Time) string {
	name := at.Format(nameLayout)
	for n := 2; n < 10; n++ {
		if _, err := os.Stat(filepath.Join(folder, name)); err != nil {
			break
		}
		name = at.Format(nameLayout) + "-" + strconv.Itoa(n)
	}
	return name
}

// List gives the copies of the folder, the newest first.
func (b *Backup) List(ctx context.Context) ([]Report, error) {
	folder := b.o.Folder()
	if folder == "" {
		return nil, ErrNoFolder
	}
	if err := reach(ctx, folder); err != nil {
		return nil, err
	}
	names, err := copies(folder)
	if err != nil {
		return nil, err
	}
	out := make([]Report, 0, len(names))
	for _, name := range names {
		m, err := readManifest(folder, name)
		if err != nil {
			m.Problem = err.Error()
		}
		out = append(out, m.Report)
	}
	return out, nil
}

// prune keeps each copy of the last days and the newest copy of each of the last weeks. It removes the files that no
// copy names.
func (b *Backup) prune(folder string) error {
	names, err := copies(folder)
	if err != nil {
		return err
	}
	days := b.o.KeepDays()
	if days <= 0 {
		days = defaultDays
	}
	keep := kept(names, b.o.Now(), time.Duration(days)*daily)
	var errs []error
	for _, name := range names {
		if !slices.Contains(keep, name) {
			errs = append(errs, os.RemoveAll(filepath.Join(folder, name)))
		}
	}
	// The rest of a run that stopped.
	left, err := filepath.Glob(filepath.Join(folder, "????-??-??T??-??-??*"+tmpSuffix))
	errs = append(errs, err)
	for _, dir := range left {
		errs = append(errs, os.RemoveAll(dir))
	}
	return errors.Join(append(errs, sweep(folder, keep))...)
}

// kept gives the names to keep of names, which are newest first.
func kept(names []string, now time.Time, all time.Duration) (out []string) {
	weeks := map[[2]int]bool{}
	for i, name := range names {
		at, _ := timeOf(name)
		age := now.Sub(at)
		year, week := at.ISOWeek()
		id := [2]int{year, week}
		if i == 0 || age < all || age < keepWeeks*weekly && !weeks[id] {
			out = append(out, name)
			weeks[id] = true
		}
	}
	return out
}

// sweep removes the files that no copy of names has. A manifest that does not read stops it.
func sweep(folder string, names []string) error {
	needed := map[string]bool{}
	for _, name := range names {
		m, err := readManifest(folder, name)
		if err != nil {
			return err
		}
		for _, f := range m.Stored {
			needed[f.SHA] = true
		}
	}
	return walkFiles(filepath.Join(folder, filesDir), func(path, sha string, _ int64) error {
		if needed[sha] {
			return nil
		}
		return os.Remove(path)
	})
}
