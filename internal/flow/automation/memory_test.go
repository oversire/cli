package automation_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/flow/automation"
)

// oldData is a data folder and its core.db.
func oldData(t *testing.T) (data string, db *store.DB, write func(job, body string)) {
	t.Helper()
	data = t.TempDir()
	db, err := store.Open(t.Context(), filepath.Join(data, "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return data, db, func(job, body string) {
		t.Helper()
		writeMemoryFile(t, data, job, body)
	}
}

// writeMemoryFile writes the memory file of a job as an old daemon did.
func writeMemoryFile(t *testing.T, data, job, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(data, "automation"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, "automation", job+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// load gives the value n of the memory of a job; 0: no memory.
func load(m *automation.Memory, job string) (int, error) {
	var v struct {
		N int `json:"n"`
	}
	err := m.Load(job, &v)
	return v.N, err
}

// The copy of the old files into core.db. Each case also has a second start on changed files.
func TestMoveState(t *testing.T) {
	const guard = "{\n  \"n\": 1\n}\n"
	for _, c := range []struct {
		name  string
		files map[string]string
		want  map[string]int // the value of each job that loads
		stops string         // the job that must stop
	}{
		{name: "no file", want: map[string]int{"guard": 0}},
		{name: "good files", files: map[string]string{"guard": guard, "epics": `{"n":2}`}, want: map[string]int{"guard": 1, "epics": 2, "flaky": 0}},
		{name: "one bad file", files: map[string]string{"guard": guard, "epics": "{"}, want: map[string]int{"guard": 1}, stops: "epics"},
		{name: "an empty file", files: map[string]string{"guard": ""}, stops: "guard"},
	} {
		t.Run(c.name, func(t *testing.T) {
			data, db, write := oldData(t)
			// The second start finds changed files, as after a downgrade.
			for _, second := range []string{"", `{"n":9}`} {
				for job, body := range c.files {
					if second != "" {
						body = second
					}
					write(job, body)
				}
				if err := automation.MoveState(t.Context(), data, db); err != nil {
					t.Fatal(err)
				}
			}
			m := automation.NewMemory(db)
			for job, want := range c.want {
				if got, err := load(m, job); got != want || err != nil {
					t.Errorf("%s: %d %v", job, got, err)
				}
			}
			all, err := m.All()
			if c.stops != "" {
				if _, loadErr := load(m, c.stops); loadErr == nil || err == nil || !strings.Contains(loadErr.Error(), "the job "+c.stops) {
					t.Errorf("%s: %v; all: %v", c.stops, loadErr, err)
				}
				return
			}
			old := map[string]json.RawMessage{}
			for job, body := range c.files {
				old[job] = json.RawMessage(body)
			}
			got, _ := json.Marshal(all)
			if want, _ := json.Marshal(old); err != nil || string(got) != string(want) {
				t.Errorf("all: %s %v, want %s", got, err, want)
			}
		})
	}
}

// A file that does not read stops its job until a start reads it. A folder that does not read stops the start.
func TestMoveStateOfWhatDoesNotRead(t *testing.T) {
	data, db, write := oldData(t)
	path := filepath.Join(data, "automation", "guard.json")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	write("epics", `{"n":2}`)
	start := func() {
		t.Helper()
		if err := automation.MoveState(t.Context(), data, db); err != nil {
			t.Fatal(err)
		}
	}
	start()
	m := automation.NewMemory(db)
	if _, err := load(m, "guard"); err == nil {
		t.Error("the job starts with an empty memory")
	}
	if got, err := load(m, "epics"); got != 2 || err != nil {
		t.Errorf("epics: %d %v", got, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	write("guard", `{"n":1}`)
	start()
	if got, err := load(m, "guard"); got != 1 || err != nil {
		t.Errorf("guard: %d %v", got, err)
	}

	if runtime.GOOS == "windows" {
		return // a read below a file gives "does not exist" there, and Windows is never the home
	}
	bad, other, _ := oldData(t)
	if err := os.WriteFile(filepath.Join(bad, "automation"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := automation.MoveState(t.Context(), bad, other); err == nil {
		t.Error("a folder that does not read: no error")
	}
}
