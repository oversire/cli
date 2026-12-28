package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// The old files are the files of the data folder that a database has a copy of: see the table copies. They go to
// <data>/old, and they are deleted later.
const (
	oldDir = "old"
	// movedKind has one document for each file that went to oldDir. The id is the name of its mark, the body the time
	// of the move in Unix ms.
	movedKind = "store.moved"
	// moveAfter is the time after a copy in which the release before still finds the file.
	moveAfter   = 3 * 24 * time.Hour
	deleteAfter = 14 * 24 * time.Hour
)

// sqliteSuffixes are the names of a database file and of the files that SQLite finds by that name.
var sqliteSuffixes = []string{"", "-wal", "-shm"} //nolint:gochecknoglobals // a fixed list

// OldFiles moves the old files of a data folder away.
type OldFiles struct {
	Data string
	// DBs have the marks. The first one keeps the times of the moves.
	DBs []*DB
	// Folder gives the folder of each name that is not in Data.
	Folder map[string]string
	// Empty names the folders of Data that no code writes. An empty one is removed.
	Empty []string
	// Unused gives an error for a database that is open.
	Unused func(ctx context.Context, path string) error
}

// Tally counts files and their bytes.
type Tally struct {
	Files int
	Bytes int64
}

// Move moves each copied file to <data>/old when its copy is 3 days old or more, and the last backup, at saved, is
// after the copy. unsaved counts the files that no backup has yet. A file moves one time: when it is in its folder
// again, it stays.
func (o *OldFiles) Move(ctx context.Context, now, saved time.Time) (moved Tally, unsaved int, err error) {
	copies, err := o.copies(ctx)
	if err != nil {
		return moved, 0, err
	}
	times, err := o.moveTimes(ctx)
	if err != nil {
		return moved, 0, err
	}
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(copies)) {
		if _, done := times[name]; done {
			continue
		}
		from := filepath.Join(o.Data, filepath.FromSlash(name))
		if folder := o.Folder[name]; folder != "" {
			from = filepath.Join(folder, filepath.FromSlash(name))
		}
		to := o.path(name)
		// A file in old with no time is from a move that a stop or a restore cut from its record.
		if _, there := size(to); !there {
			bytes, there := size(from)
			switch {
			case !there:
				continue
			case !copies[name].Before(saved):
				unsaved++
				continue
			case now.Sub(copies[name]) < moveAfter:
				continue
			}
			if err := o.move(ctx, from, to); err != nil {
				errs = append(errs, fmt.Errorf("store: move %s: %w", name, err))
				continue
			}
			moved.Files++
			moved.Bytes += bytes
		}
		errs = append(errs, o.DBs[0].Docs(movedKind).Put(ctx, name, now.UnixMilli()))
	}
	for _, name := range o.Empty {
		dir := filepath.Join(o.Data, name)
		if info, err := os.Lstat(dir); err == nil && info.IsDir() {
			_ = os.Remove(dir) // it fails when the folder is not empty
		}
	}
	return moved, unsaved, errors.Join(errs...)
}

// Delete removes each file that went to <data>/old 14 days ago or more, and then each folder of old that is empty.
func (o *OldFiles) Delete(ctx context.Context, now time.Time) (gone Tally, err error) {
	times, err := o.moveTimes(ctx)
	if err != nil {
		return gone, err
	}
	var errs []error
	for name, at := range times {
		path := o.path(name)
		bytes, there := size(path)
		if !there || now.Sub(at) < deleteAfter {
			continue
		}
		for _, suffix := range sqliteSuffixes {
			if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("store: delete %s: %w", name, err))
			}
		}
		if _, still := size(path); still {
			continue
		}
		gone.Files++
		gone.Bytes += bytes
		for dir := filepath.Dir(path); dir != filepath.Clean(o.Data) && os.Remove(dir) == nil; {
			dir = filepath.Dir(dir)
		}
	}
	return gone, errors.Join(errs...)
}

// path gives the place of the old file name in <data>/old.
func (o *OldFiles) path(name string) string {
	return filepath.Join(o.Data, oldDir, filepath.FromSlash(name))
}

func (o *OldFiles) move(ctx context.Context, from, to string) error {
	if filepath.Ext(from) == ".db" {
		if err := o.Unused(ctx, from); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}
	_, err := Rename(from, to)
	return err
}

// copies gives the time of the copy of each old file.
func (o *OldFiles) copies(ctx context.Context) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for _, db := range o.DBs {
		if err := db.marks(ctx, out); err != nil {
			return nil, fmt.Errorf("store: read the copies of %s: %w", filepath.Base(db.path), err)
		}
	}
	return out, nil
}

func (db *DB) marks(ctx context.Context, into map[string]time.Time) error {
	rows, err := db.read.QueryContext(ctx, "SELECT name, at FROM copies")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var at int64
		if err := rows.Scan(&name, &at); err != nil {
			return err
		}
		into[name] = time.UnixMilli(at)
	}
	return rows.Err()
}

// moveTimes gives the time of the move of each file that went to <data>/old.
func (o *OldFiles) moveTimes(ctx context.Context) (map[string]time.Time, error) {
	docs, err := o.DBs[0].Docs(movedKind).All(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, doc := range docs {
		var at int64
		if err := json.Unmarshal(doc.Body, &at); err != nil {
			return nil, fmt.Errorf("store: the move of %s: %w", doc.ID, err)
		}
		out[doc.ID] = time.UnixMilli(at)
	}
	return out, nil
}

// size gives the bytes of the file at path with its -wal and -shm files. there is false when path is not there.
func size(path string) (bytes int64, there bool) {
	for i, suffix := range sqliteSuffixes {
		if info, err := os.Stat(path + suffix); err == nil {
			bytes += info.Size()
			there = there || i == 0
		}
	}
	return bytes, there
}

// Rename moves the file from to the name to, with its -wal and -shm files when they are there: all or none, because
// SQLite finds them by the name of the database. found is false when none of them is there.
func Rename(from, to string) (found bool, err error) {
	var done []string
	for _, suffix := range sqliteSuffixes {
		err := os.Rename(from+suffix, to+suffix)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			for _, moved := range done {
				err = errors.Join(err, os.Rename(to+moved, from+moved))
			}
			return false, err
		}
		done = append(done, suffix)
	}
	return len(done) > 0, nil
}
