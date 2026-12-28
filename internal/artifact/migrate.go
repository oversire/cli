package artifact

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/oversire/cli/internal/core/config"
	artifacts "github.com/trebi-ai/trebi-artifacts"
)

// v1Record is a record of the v1 book, with the ticket key that the old rule used in the id.
type v1Record struct {
	Key     string            `json:"key"`
	Tracker map[string]string `json:"tracker"`
	Record
}

// readRecords gives the records of the records file of root, with its bytes raw. A v1 book (a bare map) is converted
// first: each record gets its own id, its name, its ticket and its project. The store folders, the comments and the
// portable copies move with it; the link tokens stay, so /artifacts/<token> keeps working. The file becomes a v2
// book, so a second try after a crash has the same ids.
func readRecords(root string, raw []byte) (map[string]Record, error) {
	var file bookFile
	if err := json.Unmarshal(raw, &file); err == nil && file.V == 2 {
		return file.Records, nil
	}
	path := filepath.Join(root, "records.json")
	var old map[string]v1Record
	if err := json.Unmarshal(raw, &old); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// A copy of the v1 book, so a crash before the rename loses nothing.
	if err := config.WriteFile(filepath.Join(root, "records.v1.json"), raw, 0o600); err != nil {
		return nil, err
	}
	made := map[string]bool{}
	names := map[string]bool{}
	records := map[string]Record{}
	for _, legacy := range v1Order(old) {
		v1rec := old[legacy]
		name := v1Name(v1rec, names)
		names[name] = true
		id, err := NewID(Slug(name), made, nil)
		if err != nil {
			return nil, err
		}
		made[id] = true
		records[id] = v1rec.v2(id, name, legacy)
		if err := moveV1Files(root, legacy, id); err != nil {
			return nil, err
		}
	}
	if err := migrateComments(root, old, records); err != nil {
		return nil, err
	}
	raw, err := json.MarshalIndent(bookFile{V: 2, Records: records}, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := config.WriteFile(path, raw, 0o600); err != nil {
		return nil, err
	}
	if len(records) > 0 {
		log.Printf("artifact: moved %d records of the v1 book to the v2 book", len(records))
	}
	return records, nil
}

// v1Order gives the ids of a v1 book in the order of the ticket key, then of the name.
func v1Order(old map[string]v1Record) []string {
	ids := make([]string, 0, len(old))
	for id := range old {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := old[ids[i]], old[ids[j]]
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Name < b.Name
	})
	return ids
}

// v1Name gives the name of a v1 record in the v2 book: its name, or its key and name when the name is empty,
// reserved or taken.
func v1Name(rec v1Record, taken map[string]bool) string {
	name := rec.Name
	if name == "" || reserved(name) || taken[name] {
		name = strings.ToLower(rec.Key) + "-" + rec.Name
		if len(name) > 64 {
			name = name[:64]
		}
	}
	return name
}

// v2 gives the v2 record of a v1 record.
func (v v1Record) v2(id, name, legacy string) Record {
	rec := v.Record
	rec.ID, rec.Name, rec.Legacy = id, name, legacy
	rec.Tickets = []string{v.Key}
	rec.Project = ProjectOf(v.Key)
	tracker := map[string]map[string]string{v.Key: {}}
	for target, u := range v.Tracker {
		tracker[v.Key][target] = u
	}
	rec.Tracker = tracker
	return rec
}

// moveV1Files moves the store folder of a v1 record to its new id, and removes its portable and inbox folders.
func moveV1Files(root, legacy, id string) error {
	src, dst := filepath.Join(root, "store", legacy), filepath.Join(root, "store", id)
	if _, err := os.Stat(dst); err == nil {
		// A crash after the rename: the folder is already there.
	} else if _, err := os.Stat(src); err == nil {
		if err := os.Rename(src, dst); err != nil {
			return err
		}
	}
	_ = os.RemoveAll(filepath.Join(root, "portable", legacy))
	_ = os.RemoveAll(filepath.Join(root, "inbox", legacy))
	return nil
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
	return config.WriteFile(path, raw, 0o600)
}
