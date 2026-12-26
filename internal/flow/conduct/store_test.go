package conduct

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/usage"
)

func TestStoreSavesAndLoadsARun(t *testing.T) {
	s := NewStore(t.TempDir())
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
	if st, err := os.Stat(filepath.Join(s.dir, "r-4a44bd.json")); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", st, err)
	}
	// A folder that does not exist yet has no run and no error.
	if none, err := NewStore(filepath.Join(t.TempDir(), "conduct")).Load(); err != nil || none != nil {
		t.Fatalf("%v %v", none, err)
	}
}

func TestStoreLoadSkipsABadFile(t *testing.T) {
	s := NewStore(t.TempDir())
	if err := s.Save(run("r-good", ConductRunning, t0)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "r-bad.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "r-noid.json"), []byte(`{"state":"running"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "notes.txt"), []byte("not a run"), 0o600); err != nil {
		t.Fatal(err)
	}
	runs, err := s.Load()
	if err == nil || !strings.Contains(err.Error(), "r-bad.json:") || !strings.Contains(err.Error(), "r-noid.json: no run id") {
		t.Fatalf("%v", err)
	}
	if len(runs) != 1 || runs[0].ID != "r-good" {
		t.Fatalf("%+v", runs)
	}
}
