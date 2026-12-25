package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
)

var (
	ErrInUse = errors.New("backup: the daemon runs. Stop it first: oversire daemon uninstall")
	ErrNewer = errors.New("backup: the copy is of a newer version. Update oversire first")
)

// Restore puts the copy name back as the database and the files of the data folder. No process must have the
// database open. The database from before stays next to the new one. Each reader of the events starts again, because
// the copy gets a new event epoch.
func (b *Backup) Restore(ctx context.Context, name, data string) (Report, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	folder := b.o.Folder()
	if name == "" {
		return Report{}, ErrNoCopy
	}
	m, err := b.open(ctx, folder, name)
	if err != nil {
		return m.Report, err
	}
	if err := b.inspect(ctx, &state{}, filepath.Join(folder, name), m, ""); err != nil {
		return m.Report, fmt.Errorf("backup: the check of the copy %s failed: %w", name, err)
	}
	if err := b.known(ctx, filepath.Join(folder, name, dbName)); err != nil {
		return m.Report, err
	}
	db := filepath.Join(data, dbName)
	if err := unused(ctx, db); err != nil {
		return m.Report, err
	}
	next := db + ".restore"
	if err := stage(ctx, next, filepath.Join(folder, name, dbName)); err != nil {
		return m.Report, err
	}
	if err := putFiles(b.o.Files, filepath.Join(folder, filesDir), m.Stored); err != nil {
		return m.Report, err
	}
	m.Aside, err = swap(db, next, db+".before-"+b.o.Now().UTC().Format(nameLayout))
	return m.Report, err
}

// known refuses a copy with schema steps that this program does not have.
func (b *Backup) known(ctx context.Context, path string) error {
	have, err := b.o.Schema(ctx)
	if err != nil {
		return err
	}
	copied, err := Schema(ctx, path)
	if err != nil {
		return err
	}
	for owner, n := range copied {
		if n > have[owner] {
			return fmt.Errorf("%w (%s)", ErrNewer, owner)
		}
	}
	return nil
}

// unused gives ErrInUse when another connection holds the database: an exclusive lock then fails. A database that is
// not there or does not open has no user.
func unused(ctx context.Context, path string) error {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	db, err := sql.Open("sqlite", store.URI(path)+"?_pragma=busy_timeout(1000)")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA locking_mode=EXCLUSIVE", "BEGIN EXCLUSIVE", "COMMIT"} {
		_, err := db.ExecContext(ctx, q)
		if err != nil && (strings.Contains(err.Error(), "SQLITE_BUSY") || strings.Contains(err.Error(), "database is locked")) {
			return ErrInUse
		}
		if err != nil {
			break // a damaged database, which the restore replaces
		}
	}
	return nil
}

// stage makes path a copy of the database from, with a new event epoch.
func stage(ctx context.Context, path, from string) (err error) {
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := copyFile(path, from, ""); err != nil {
		return fmt.Errorf("backup: copy the database: %w", err)
	}
	db, err := store.Open(ctx, path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return event.NewEpoch(ctx, db)
}

// putFiles copies the files of the copy that the data folder does not have.
func putFiles(to, from string, files []stored) error {
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	for _, f := range files {
		if err := copyBytes(to, from, f); err != nil {
			return err
		}
	}
	return nil
}

// swap moves the database db to aside and next to db. It gives aside, or "" when there was no database.
func swap(db, next, aside string) (moved string, err error) {
	var done []string // the suffixes that are at aside
	back := func() error {
		var errs []error
		for _, suffix := range done {
			errs = append(errs, os.Rename(aside+suffix, db+suffix))
		}
		return errors.Join(errs...)
	}
	// SQLite finds the WAL file by the name of the database, so the three move together.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		err := os.Rename(db+suffix, aside+suffix)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", errors.Join(fmt.Errorf("backup: move the database aside: %w", err), back())
		}
		done = append(done, suffix)
	}
	if err := os.Rename(next, db); err != nil {
		return "", errors.Join(fmt.Errorf("backup: put the copy back: %w", err), back())
	}
	if len(done) == 0 {
		return "", nil
	}
	return aside, nil
}
