// Package usagetest opens the events of a daemon for a test.
package usagetest

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/usage"
)

// Open gives the events on two new files in a temporary folder. A nil clock is time.Now.
func Open(t testing.TB, clock func() time.Time) *usage.Events {
	t.Helper()
	s, _ := OpenCore(t, clock)
	return s
}

// OpenCore is Open that also gives core.db, for a test that changes the file.
func OpenCore(t testing.TB, clock func() time.Time) (*usage.Events, *store.DB) {
	t.Helper()
	dir := t.TempDir()
	open := func(name string) *store.DB {
		db, err := store.Open(t.Context(), filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	core := open("core.db")
	s, err := usage.NewEvents(t.Context(), core, open("telemetry.db"), clock)
	if err != nil {
		t.Fatal(err)
	}
	return s, core
}

// OpenWriter gives the events and a row writer of the machine mini. The run r1 is a run of OVERSIRE-9.
func OpenWriter(t testing.TB, sessions session.RowSessions, human string) (*usage.Events, *session.Writer) {
	t.Helper()
	events := Open(t, time.Now)
	runs := func(run string) string {
		if run == "r1" {
			return "OVERSIRE-9"
		}
		return ""
	}
	return events, session.NewWriter(events, event.NewResolver(events.Log(), runs), sessions, "mini", human, nil)
}
