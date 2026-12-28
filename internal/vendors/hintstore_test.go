package vendors_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/vendors"
)

var hintT0 = time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)

// openHints gives a hint store on a new core.db.
func openHints(t *testing.T) (*vendors.HintStore, *store.DB) {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := vendors.MoveState(context.Background(), t.TempDir(), db); err != nil {
		t.Fatal(err)
	}
	return vendors.NewHintStore(db), db
}

func TestHintsLiveThroughARestart(t *testing.T) {
	s, _ := openHints(t)
	ctx := context.Background()
	a := vendors.NewHints(3)
	if err := a.Keep(ctx, s); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"e1", "e2", "e3", "e4"} {
		a.Append(vendors.ProviderEvent{ID: id, Provider: "github", Kind: "ci", Action: "completed", At: hintT0})
	}
	a.Flush(ctx)
	b := vendors.NewHints(3)
	if err := b.Keep(ctx, s); err != nil {
		t.Fatal(err)
	}
	p := b.Page(0, 0)
	if p.Head != 4 || len(p.Events) != 3 || p.Events[0].ID != "e2" || !p.Truncated {
		t.Fatalf("%+v", p)
	}
	b.Append(vendors.ProviderEvent{ID: "e5", At: hintT0})
	if p := b.Page(4, 0); len(p.Events) != 1 || p.Head != 5 {
		t.Fatalf("%+v", p)
	}
}

func TestAppendDoesNotWaitForTheStore(t *testing.T) {
	s, core := openHints(t)
	ctx, cancel := context.WithCancel(context.Background())
	a := vendors.NewHints(3)
	if err := a.Keep(ctx, s); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() {
		a.Run(ctx) //nolint:errcheck // Run returns nil
		close(stopped)
	}()
	// Another transaction holds the writer of core.db.
	held, release := make(chan struct{}), make(chan struct{})
	written := make(chan error, 1)
	go func() {
		written <- core.Tx(context.Background(), func(*store.Tx) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	done := make(chan struct{})
	go func() {
		a.Append(vendors.ProviderEvent{ID: "e1", At: hintT0})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		close(release)
		cancel()
		t.Fatal("Append waits for the store")
	}
	close(release)
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	cancel()
	<-stopped
	b := vendors.NewHints(3)
	if err := b.Keep(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if p := b.Page(0, 0); len(p.Events) != 1 || p.Events[0].ID != "e1" {
		t.Fatalf("%+v", p)
	}
}
