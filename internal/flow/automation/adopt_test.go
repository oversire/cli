package automation_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/internal/flow/automation"
)

func TestAdopter(t *testing.T) {
	app, data := t.TempDir(), t.TempDir()
	start := time.Date(2026, 10, 22, 10, 0, 0, 0, time.UTC)
	a := automation.NewAdopter(app, filepath.Join(data, "adopted.json"))
	file := filepath.Join(app, "writeback.json")
	write := func(content string, age time.Duration) {
		t.Helper()
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		at := start.Add(-age)
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
	}
	fail := errors.New("no")
	// The steps run in order on one folder.
	for _, c := range []struct {
		name   string
		before func()
		err    error
		want   string // what take gets; empty: no call
	}{
		{name: "no file"},
		{name: "the first take", before: func() { write("one", time.Hour) }, want: "one"},
		{name: "the same file"},
		{name: "a newer file, and take fails", before: func() { write("two", time.Minute) }, err: fail, want: "two"},
		{name: "a new try after the error", want: "two"},
		{name: "taken"},
	} {
		if c.before != nil {
			c.before()
		}
		before, _ := os.ReadFile(file)
		got := ""
		err := a.Take("writeback.json", func(b []byte) error { got = string(b); return c.err })
		if after, _ := os.ReadFile(file); got != c.want || !errors.Is(err, c.err) || string(after) != string(before) {
			t.Fatalf("%s: got %q %v, file %q", c.name, got, err, after)
		}
	}
	if err := automation.NewAdopter("", filepath.Join(data, "none.json")).Take("writeback.json", func([]byte) error { return fail }); err != nil {
		t.Fatalf("no config folder: %v", err)
	}
}
