package conduct

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/usage"
)

// openCore opens core.db in the folder dir.
func openCore(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(dir, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestStoreSavesAndLoadsARun(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(openCore(t, dir), filepath.Join(dir, "conduct-files"))
	if none, err := s.Load(); err != nil || none != nil {
		t.Fatalf("%v %v", none, err)
	}
	in := run("r-4a44bd", ConductRunning, t0)
	in.Tickets[0].Until, in.Tickets[0].Tokens = &t0, &usage.TokenCounts{Input: 10}
	if err := s.Save(in); err != nil {
		t.Fatal(err)
	}
	out, err := s.Load()
	if err != nil || len(out) != 1 {
		t.Fatalf("%+v %v", out, err)
	}
	want, _ := json.Marshal(in)
	got, _ := json.Marshal(out[0])
	if string(got) != string(want) {
		t.Fatalf("got\n%s", got)
	}
}

// The copy of the run files into core.db. Each case also has a second start on changed files.
func TestMoveState(t *testing.T) {
	// The run is in the middle: one ticket is merged and one works.
	middle := run("r-4a44bd", ConductRunning, t0)
	middle.Tickets = append(openTickets(1), middle.Tickets...)
	middle.Tickets[0].State = WorkerMerged
	file, err := json.MarshalIndent(middle, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	good := string(file) + "\n"
	for _, c := range []struct {
		name  string
		files map[string]string // "" makes a folder: a file that does not read
		runs  string
		bad   []string // in the error of the load
	}{
		{name: "no file"},
		{name: "good files", files: map[string]string{"r-4a44bd.json": good, "notes.txt": "not a run"}, runs: "r-4a44bd"},
		{name: "bad files", files: map[string]string{"r-4a44bd.json": good, "r-bad.json": "{", "r-noid.json": `{"state":"running"}`, "r-dir.json": ""},
			runs: "r-4a44bd", bad: []string{"r-bad: ", "r-noid: no run id"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := t.TempDir()
			db := openCore(t, data)
			// The second start finds changed files, as after a downgrade.
			for _, second := range []bool{false, true} {
				for name, body := range c.files {
					path := filepath.Join(data, "conduct", name)
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if second && body != "" {
						body = strings.ReplaceAll(body, "Map canvas", "An old title")
					}
					if body == "" {
						err = os.MkdirAll(path, 0o700)
					} else {
						err = os.WriteFile(path, []byte(body), 0o600)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := MoveState(t.Context(), data, db); err != nil {
					t.Fatal(err)
				}
			}
			s := NewStore(db, filepath.Join(data, "conduct-files"))
			runs, err := s.Load()
			if ids(runs) != c.runs || (err != nil) != (c.bad != nil) {
				t.Fatalf("%q %v", ids(runs), err)
			}
			for _, want := range c.bad {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%v", err)
				}
			}
			if c.runs == "" {
				return
			}
			// The run goes on: the worker that works reports, and its ticket merges.
			e := NewEngine(s, nil, nil, nil)
			if _, err := e.Report("r-4a44bd", "OVERSIRE-1068", ConductReport{Verdict: "done"}, bot); err != nil {
				t.Fatal(err)
			}
			r, err := e.Merged("r-4a44bd", "OVERSIRE-1068", ConductMerge{State: MergeDone}, bot)
			if err != nil || r.Tickets[1].State != WorkerMerged || r.Tickets[1].Title != "Map canvas" || len(r.Log) != len(middle.Log)+2 {
				t.Errorf("%+v %v", r, err)
			}
		})
	}
}
