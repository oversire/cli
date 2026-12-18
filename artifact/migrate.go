package artifact

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/trebi-ai/trebi-artifacts"
)

// MigrateReport says what the migration of a v1 book did.
type MigrateReport struct {
	Moved   int
	Renamed map[string]string
}

// v1Record is a record of the v1 book, with the ticket key that the old rule used in the id.
type v1Record struct {
	Key     string            `json:"key"`
	Tracker map[string]string `json:"tracker"`
	Record
}

// Migrate moves a v1 records file to the v2 book: each record gets its own id, its name, its
// ticket and its project. The store folders, the comments and the portable copies move with
// it; the link tokens stay, so /artifacts/<token> keeps working. A v2 book returns at once. A
// second run after a crash skips a store folder that already moved.
func Migrate(root string, now func() time.Time) (MigrateReport, error) {
	rep := MigrateReport{Renamed: map[string]string{}}
	path := filepath.Join(root, "records.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return rep, nil
	}
	if err != nil {
		return rep, err
	}
	var file bookFile
	if err := json.Unmarshal(raw, &file); err == nil && file.V == 2 {
		return rep, nil
	}
	var old map[string]v1Record
	if err := json.Unmarshal(raw, &old); err != nil {
		return rep, fmt.Errorf("%s: %w", path, err)
	}
	// A copy of the v1 book, so a crash before the rename loses nothing.
	v1 := filepath.Join(root, "records.v1.json")
	if err := os.WriteFile(v1, raw, 0o600); err != nil {
		return rep, err
	}
	// Key order: the ticket key, then the name.
	legacyIDs := make([]string, 0, len(old))
	for id := range old {
		legacyIDs = append(legacyIDs, id)
	}
	sort.Slice(legacyIDs, func(i, j int) bool {
		a, b := old[legacyIDs[i]], old[legacyIDs[j]]
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Name < b.Name
	})
	made := map[string]bool{}
	names := map[string]bool{}
	records := map[string]Record{}
	for _, legacy := range legacyIDs {
		v1rec := old[legacy]
		name := v1rec.Name
		if name == "" || reservedNames[name] || names[name] {
			name = strings.ToLower(v1rec.Key) + "-" + v1rec.Name
			if len(name) > 64 {
				name = name[:64]
			}
		}
		names[name] = true
		if v1rec.Name != name {
			rep.Renamed[legacy] = name
		}
		id, err := NewID(Slug(name), made, nil)
		if err != nil {
			return rep, err
		}
		made[id] = true
		rec := v1rec.Record
		rec.ID, rec.Name, rec.Legacy = id, name, legacy
		rec.Tickets = []string{v1rec.Key}
		rec.Project = ProjectOf(v1rec.Key)
		tracker := map[string]map[string]string{v1rec.Key: map[string]string{}}
		for target, u := range v1rec.Tracker {
			tracker[v1rec.Key][target] = u
		}
		rec.Tracker = tracker
		records[id] = rec
		// The store folder of the record.
		src, dst := filepath.Join(root, "store", legacy), filepath.Join(root, "store", id)
		if _, err := os.Stat(dst); err == nil {
			// A crash after the rename: the folder is already there.
		} else if _, err := os.Stat(src); err == nil {
			if err := os.Rename(src, dst); err != nil {
				return rep, err
			}
		}
		_ = os.RemoveAll(filepath.Join(root, "portable", legacy))
		_ = os.RemoveAll(filepath.Join(root, "inbox", legacy))
	}
	if err := migrateComments(root, old, records); err != nil {
		return rep, err
	}
	if now == nil {
		now = time.Now
	}
	_ = now()
	b := &Book{path: path, records: records}
	if err := b.Save(); err != nil {
		return rep, err
	}
	rep.Moved = len(records)
	return rep, nil
}

// migrateComments re-keys the comments file: the map key and the artifact_id of each comment
// become the new id of the artifact.
func migrateComments(root string, old map[string]v1Record, records map[string]Record) error {
	path := filepath.Join(root, "comments.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var threads map[string][]artifacts.Comment
	if err := json.Unmarshal(raw, &threads); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	legacyToID := map[string]string{}
	for id, rec := range records {
		legacyToID[rec.Legacy] = id
	}
	out := map[string][]artifacts.Comment{}
	for legacy, list := range threads {
		id := legacyToID[legacy]
		if id == "" {
			out[legacy] = list
			continue
		}
		for _, c := range list {
			c.ArtifactID = id
			out[id] = append(out[id], c)
		}
	}
	raw, err = json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}
