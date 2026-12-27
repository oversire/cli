package review

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/oversire/cli/internal/code/review/reviewtest"
)

func TestMoveState(t *testing.T) {
	t.Parallel()
	const (
		merged = `{"key":"APP-1","kind":"code","root":"/w","comments":[{"id":"c1","anchor":{},"text":"Name it."}],` +
			`"rounds":[{"n":1,"verdict":"approve"}],"mergedAt":"2026-01-02T03:04:05Z","backfilled":true}`
		plan = `{"key":"APP-2","kind":"plan","plan":{"key":"APP-2","version":2,"title":"The plan","blocks":[]},` +
			`"comments":[{"id":"c2","anchor":{},"text":"Why?"}],"rounds":[]}`
	)
	ctx := context.Background()
	data := t.TempDir()
	write := func(name, body string) {
		file := filepath.Join(data, "reviews", name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &rig{Fakes: reviewtest.NewFakes(t)}
	// start copies the old files and gives the state that an engine of a new start has.
	start := func() (got []string) {
		if err := MoveState(ctx, data, r.DB); err != nil {
			t.Fatal(err)
		}
		e := r.engine()
		got = e.Folders(ctx)
		for _, key := range []string{"APP-1", "APP-2", "APP-3", "APP-4"} {
			d, err := e.Get(ctx, key, "", Fold{})
			if err != nil {
				continue
			}
			got = append(got, key+" "+string(d.Summary.State))
			for _, c := range d.Comments {
				got = append(got, c.Text)
			}
			if d.Plan != nil {
				got = append(got, d.Plan.Title)
			}
		}
		return got
	}

	if got := start(); len(got) != 0 {
		t.Fatalf("no folder: %v", got)
	}

	write("code-APP-1.json", merged)
	write("plan-APP-2.json", plan)
	write("code-APP-3.json", `{"key":"APP-3","kind":"code",`)
	write("roots.json", `["/w"]`)
	write("other.json", `{}`)
	// A file that does not read must not stop the start.
	if err := os.Symlink(t.TempDir(), filepath.Join(data, "reviews", "code-APP-0.json")); err != nil {
		t.Log("no symlink:", err)
	}
	want := []string{"/w", "APP-1 merged", "Name it.", "APP-2 ready", "Why?", "The plan"}
	if got := start(); !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}

	// A second start copies nothing: a change of an old file has no effect.
	write("plan-APP-2.json", merged)
	write("code-APP-3.json", `{"key":"APP-3","kind":"code","root":"/w","mergedAt":"2026-01-02T03:04:05Z"}`)
	write("roots.json", `["/x"]`)
	if got := start(); !slices.Equal(got, want) {
		t.Fatalf("after a second start: %q", got)
	}
}
