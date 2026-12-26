package session

import (
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestNormalKey(t *testing.T) {
	if k, err := NormalKey(" oversire-12 "); err != nil || k != "OVERSIRE-12" {
		t.Fatal(k, err)
	}
	for _, bad := range []string{"", "12", "OVERSIRE", "../X-1", "X-1/2"} {
		if _, err := NormalKey(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func add(t *testing.T, l *Ledger, s TicketSession) {
	t.Helper()
	if err := l.Add(s); err != nil {
		t.Fatal(err)
	}
}

func TestLedgerAddSessionsItems(t *testing.T) {
	l := NewLedger(t.TempDir())
	t0 := time.Date(2026, 11, 8, 10, 0, 0, 0, time.UTC)
	add(t, l, TicketSession{Key: "A-1", Harness: "claude", Session: "s2", Role: "work", At: t0.Add(time.Hour)})
	add(t, l, TicketSession{Key: "A-1", Harness: "claude", Session: "s1", Role: "new", At: t0})
	add(t, l, TicketSession{Key: "B-2", Harness: "claude", Session: "s1", Role: "new", At: t0})
	got, err := l.Sessions("A-1")
	if err != nil || len(got) != 2 || got[0].Session != "s1" || got[1].Session != "s2" {
		t.Fatal(got, err)
	}
	items, _ := l.Items("s1")
	if !reflect.DeepEqual(items, []string{"A-1", "B-2"}) {
		t.Fatal(items)
	}
	if none, _ := l.Sessions("C-3"); len(none) != 0 {
		t.Fatal(none)
	}
}

func TestLedgerAddSameSessionUpdates(t *testing.T) {
	l := NewLedger(t.TempDir())
	t0 := time.Date(2026, 11, 8, 10, 0, 0, 0, time.UTC)
	add(t, l, TicketSession{Key: "A-1", Harness: "claude", Session: "s1", Role: "work", At: t0})
	add(t, l, TicketSession{Key: "A-1", Harness: "claude", Session: "s1", Role: "work", At: t0.Add(time.Minute)})
	got, _ := l.Sessions("A-1")
	if len(got) != 1 || !got[0].At.Equal(t0.Add(time.Minute)) {
		t.Fatal(got)
	}
}

func TestLedgerClose(t *testing.T) {
	l := NewLedger(t.TempDir())
	add(t, l, TicketSession{Key: "A-1", Harness: "claude", Session: "s1", Role: "new", At: time.Now()})
	if err := l.Close("A-1", "s1"); err != nil {
		t.Fatal(err)
	}
	if items, _ := l.Items("s1"); len(items) != 0 {
		t.Fatal(items)
	}
	got, _ := l.Sessions("A-1")
	if !got[0].Done {
		t.Fatal(got)
	}
}

func TestLedgerKeys(t *testing.T) {
	l := NewLedger(filepath.Join(t.TempDir(), "tickets"))
	if keys, err := l.Keys(); err != nil || len(keys) != 0 {
		t.Fatal(keys, err)
	}
	add(t, l, TicketSession{Key: "B-2", Session: "s"})
	add(t, l, TicketSession{Key: "A-1", Session: "s"})
	if keys, err := l.Keys(); err != nil || !slices.Equal(keys, []string{"A-1", "B-2"}) {
		t.Fatal(keys, err)
	}
}

func TestLedgerCurrent(t *testing.T) {
	l := NewLedger(t.TempDir())
	t0 := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	if k, err := l.Current("s1"); err != nil || k != "" {
		t.Fatalf("empty: %q %v", k, err)
	}
	for _, r := range []TicketSession{
		{Key: "A-1", Session: "s1", Role: "work", At: t0},
		{Key: "A-2", Session: "s1", Role: "new", At: t0.Add(2 * time.Hour)},
		{Key: "A-3", Session: "s1", Role: "work", At: t0.Add(time.Hour)},
		{Key: "A-4", Session: "s2", Role: "work", At: t0.Add(3 * time.Hour)},
	} {
		add(t, l, r)
	}
	if k, _ := l.Current("s1"); k != "A-3" {
		t.Fatalf("work wins: %q", k)
	}
	if err := l.Close("A-3", "s1"); err != nil {
		t.Fatal(err)
	}
	if err := l.Close("A-1", "s1"); err != nil {
		t.Fatal(err)
	}
	if k, _ := l.Current("s1"); k != "A-2" {
		t.Fatalf("open record: %q", k)
	}
	if k, _ := l.Current(""); k != "" {
		t.Fatalf("no session: %q", k)
	}
}

func TestLedgerBySession(t *testing.T) {
	l := NewLedger(t.TempDir())
	t0 := time.Date(2026, 11, 8, 10, 0, 0, 0, time.UTC)
	add(t, l, TicketSession{Key: "B-2", Harness: "claude", Session: "s1", Role: "plan", At: t0.Add(time.Hour)})
	add(t, l, TicketSession{Key: "A-1", Harness: "claude", Session: "s1", Role: "new", At: t0})
	add(t, l, TicketSession{Key: "A-1", Harness: "claude", Session: "s2", Role: "work", At: t0})
	got, err := l.BySession()
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	if s1 := got["s1"]; len(s1) != 2 || s1[0].Key != "A-1" || s1[1].Key != "B-2" {
		t.Fatal(s1)
	}
}
