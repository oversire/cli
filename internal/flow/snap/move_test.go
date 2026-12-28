package snap_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/internal/fleet/fleettest"
	"github.com/oversire/cli/internal/flow/snap"
	"github.com/oversire/cli/internal/settings"
)

func TestMoveState(t *testing.T) {
	const (
		open    = "2026-12-20-090000-app"
		partial = "2026-12-21-090000-app"
		bad     = "2026-12-22-090000"
		bare    = "2026-12-23-090000" // a folder with no basket
		basket  = `{
  "id": "%s",
  "project": "APP",
  "why": "picked",
  "revision": %d,
  "state": "%s",
  "createdAt": "%s",%s
  "shots": [{"id": "s1", "kind": "area", "width": 4, "height": 3, "marks": [], "addedAt": "%[4]s"}]
}`
		sent = `
  "key": "APP-1", "missing": ["snap-1-clean.png"], "sentAt": "2026-12-21T09:05:00Z", "itemId": "i1", "itemProject": "APP",`
	)
	ctx, data, db := context.Background(), t.TempDir(), fleettest.DB(t, t.TempDir())
	set, err := settings.Open(settings.Options{Path: filepath.Join(data, "settings.json"), Machine: "mbp"})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(data, "snaps")
	write := func(name, body string) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(body), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	// start is a start of the daemon: the copy, then a book.
	start := func() *snap.Book {
		t.Helper()
		if err := snap.MoveState(ctx, data, db); err != nil {
			t.Fatal(err)
		}
		return snap.NewBook(snap.Options{Dir: dir, DB: db, Machine: "mbp", Settings: set,
			Now: func() time.Time { return time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC) }})
	}
	list := func(b *snap.Book) string {
		t.Helper()
		all, err := b.List()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, k := range all.Baskets {
			out = append(out, fmt.Sprintf("%s %s %d %s%s", k.ID, k.State, k.Revision, k.Key, strings.Join(k.Missing, ",")))
		}
		return strings.Join(out, "; ")
	}

	if got := list(start()); got != "" {
		t.Fatalf("no folder: %s", got)
	}

	write(open+"/basket.json", fmt.Sprintf(basket, open, 3, "open", "2026-12-20T09:00:00Z", ""))
	write(open+"/s1.png", "picture 1")
	write(partial+"/basket.json", fmt.Sprintf(basket, partial, 5, "partial", "2026-12-21T09:00:00Z", sent))
	write(partial+"/s1.png", "picture 2")
	write(bad+"/basket.json", `{"id":`)
	write(bare+"/s1.png", "picture 3")
	write("notes", "no basket")
	// A file that does not read must not stop the start.
	unread := filepath.Join(dir, "2026-12-24-090000")
	if err := errors.Join(os.Mkdir(unread, 0o700), os.Symlink(t.TempDir(), filepath.Join(unread, "basket.json"))); err != nil {
		t.Log("no symlink:", err)
	}
	want := partial + " partial 5 APP-1snap-1-clean.png; " + open + " open 3 "
	b := start()
	if got := list(b); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
	for id, picture := range map[string]string{open: "picture 1", partial: "picture 2"} {
		if got, err := b.Image(id, "s1", false); err != nil || string(got) != picture {
			t.Errorf("picture of %s: %q %v", id, got, err)
		}
	}
	if n, err := b.Waiting(); n != 2 || err != nil {
		t.Errorf("waiting: %d %v", n, err)
	}
	var refusal snap.Refusal
	if _, err := b.One(bad); err == nil || errors.As(err, &refusal) {
		t.Errorf("a damaged basket: %v", err)
	}
	if _, err := b.One(bare); !errors.As(err, &refusal) || refusal.Status != 404 {
		t.Errorf("a folder with no basket: %v", err)
	}

	// A second start copies nothing: a change of an old file has no effect.
	write(open+"/basket.json", fmt.Sprintf(basket, open, 9, "open", "2026-12-20T09:00:00Z", ""))
	if got := list(start()); got != want {
		t.Fatalf("after a second start: %s", got)
	}

	// A basket with no folder is gone.
	if err := os.RemoveAll(filepath.Join(dir, partial)); err != nil {
		t.Fatal(err)
	}
	if got := list(start()); got != open+" open 3 " {
		t.Errorf("after the folder went: %s", got)
	}
	if _, err := b.One(partial); !errors.As(err, &refusal) || refusal.Status != 404 {
		t.Errorf("a basket with no folder: %v", err)
	}
}
