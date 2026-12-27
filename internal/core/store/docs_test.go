package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oversire/cli/internal/core/store"
)

func ids(t *testing.T, d *store.Docs) string {
	t.Helper()
	list, err := d.All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, doc := range list {
		out = append(out, doc.ID+string(doc.Body))
	}
	return strings.Join(out, " ")
}

func TestDocs(t *testing.T) {
	ctx, db := t.Context(), newDB(t)
	d, other := db.Docs("a.x"), db.Docs("a.y")
	for _, err := range []error{
		d.Put(ctx, "2", "b"), d.Put(ctx, "1", "a"), d.Put(ctx, "2", "c"), d.Put(ctx, "3", 3), d.Delete(ctx, "3"), d.Delete(ctx, "none"),
		other.Put(ctx, "1", "o"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := ids(t, d); got != `1"a" 2"c"` {
		t.Fatalf("documents: %s", got)
	}
	var s string
	if found, err := d.Get(ctx, "2", &s); !found || err != nil || s != "c" {
		t.Fatalf("get: %v %v %q", found, err, s)
	}
	if found, err := d.Get(ctx, "none", &s); found || err != nil {
		t.Fatalf("get of no document: %v %v", found, err)
	}
	var n int
	if found, err := d.Get(ctx, "2", &n); found || err == nil {
		t.Fatalf("get of a wrong type: %v %v", found, err)
	}
	boom := errors.New("boom")
	if err := db.Tx(ctx, func(tx *store.Tx) error { return errors.Join(d.PutTx(tx, "4", 4), boom) }); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if got := ids(t, d); got != `1"a" 2"c"` {
		t.Fatalf("after a rollback: %s", got)
	}
}

func TestCopyOnce(t *testing.T) {
	ctx, db, data := t.Context(), newDB(t), t.TempDir()
	write := func(name, body string) {
		t.Helper()
		file := filepath.Join(data, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(body), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	d := db.Docs("a.runs")
	copyRuns := func() string {
		t.Helper()
		if err := d.Copy(ctx, data, "runs/*.json", nil); err != nil {
			t.Fatal(err)
		}
		return ids(t, d)
	}
	if got := copyRuns(); got != "" {
		t.Fatalf("no file: %s", got)
	}
	write("runs/r1.json", `{"n":1}`)
	write("runs/r2.json", `{"n":`)
	if got := copyRuns(); got != `r1{"n":1} r2{"n":` {
		t.Fatalf("first copy: %s", got)
	}
	if err := errors.Join(d.Put(ctx, "r1", 5), d.Delete(ctx, "r2"), d.Put(ctx, "r3", 3)); err != nil {
		t.Fatal(err)
	}
	write("runs/r3.json", "9")
	write("runs/r4.json", "4")
	if got := copyRuns(); got != "r15 r33 r44" {
		t.Fatalf("second start: %s", got)
	}

	// A copy that stops leaves no row and no mark.
	old := open(t, filepath.Join(data, "old.db"))
	if err := old.Migrate(ctx, "test", []store.Step{{Name: "t", SQL: table}}); err != nil {
		t.Fatal(err)
	}
	add(t, old, "a")
	boom := errors.New("boom")
	calls := 0
	for _, end := range []error{boom, nil, nil} {
		err := db.ImportOnce(ctx, data, "old.db", func(tx *store.Tx) error {
			calls++
			_, err := tx.ExecContext(tx.Context(), "INSERT INTO main.t (seq, v) SELECT seq, v FROM old.t")
			return errors.Join(err, end)
		})
		if !errors.Is(err, end) {
			t.Fatalf("import: %v", err)
		}
	}
	if got := values(t, db); got != "1a" || calls != 2 {
		t.Fatalf("import: %q in %d calls", got, calls)
	}
}
