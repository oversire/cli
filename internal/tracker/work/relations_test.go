package work_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	corestore "github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/tracker/work"
)

func TestMoveRelations(t *testing.T) {
	t.Parallel()
	const old = `{"FAKE-2":{"relations":[{"kind":"blockedBy","item":{"key":"FAKE-1"}}],"at":"2026-11-18T12:00:00Z"}}`
	for _, tc := range []struct {
		name, file string
		read       string // a record that a read wrote before the copy
		want       string // the key that blocks FAKE-2
	}{
		{name: "the old file gives its relations", file: old, want: "FAKE-1"},
		{name: "no old file gives no records"},
		{name: "a damaged file gives no records", file: `{"FAKE-2":{"relations":7}}`},
		{name: "a record from a read stays", file: old, read: `{"relations":[{"kind":"blockedBy","item":{"key":"FAKE-3"}}]}`,
			want: "FAKE-3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := t.TempDir()
			db, err := corestore.Open(t.Context(), filepath.Join(data, "telemetry.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			if tc.read != "" {
				if err := db.Docs("tracker.relations").Put(t.Context(), "FAKE-2", json.RawMessage(tc.read)); err != nil {
					t.Fatal(err)
				}
			}
			// start copies the file, as a start of the daemon does, and compares the relations.
			start := func(file string) {
				t.Helper()
				if file != "" {
					if err := os.WriteFile(filepath.Join(data, "relations.json"), []byte(file), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := work.MoveState(t.Context(), data, db); err != nil {
					t.Fatal(err)
				}
				list, loaded := work.NewRelations(work.NewBoard(work.Options{}), db).Of("fake-2")
				got := ""
				for _, r := range list {
					got += r.Item.Key
				}
				if got != tc.want || loaded != (tc.want != "") {
					t.Errorf("of FAKE-2: %q %v, want %q", got, loaded, tc.want)
				}
			}
			start(tc.file)
			if tc.file != "" {
				start(`{"FAKE-2":{}}`) // a second start copies nothing
			}
		})
	}
}
