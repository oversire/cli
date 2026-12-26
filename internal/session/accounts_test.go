package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
)

type memEvents struct {
	mu       sync.Mutex
	rows     []event.Draft
	sessions []string
}

func (m *memEvents) AddSession(_ context.Context, session string, d event.Draft) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, d)
	m.sessions = append(m.sessions, session)
}

func (m *memEvents) of(kind string) []event.Draft {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []event.Draft
	for _, d := range m.rows {
		if d.Kind == kind {
			out = append(out, d)
		}
	}
	return out
}

func accountsBook(t *testing.T, patches ...Patch) (*Book, string) {
	t.Helper()
	dir := t.TempDir()
	book, _ := newBook(filepath.Join(dir, "sessions.json"))
	for _, p := range patches {
		book.Apply(p)
	}
	return book, filepath.Join(dir, "session-accounts.json")
}

func claudePatch(id, harnessSession, account string) Patch {
	return Patch{ID: id, Source: FromHook, At: t0, Harness: ptr("claude"), HarnessSession: ptr(harnessSession),
		State: ptr(PhaseWorking), DefinedAccount: ptr(account)}
}

func TestAccountsExplicitWins(t *testing.T) {
	book, path := accountsBook(t, claudePatch("s1", "h1", "claude:btd"))
	a := NewAccounts(path, book, func() time.Time { return t0 })
	if acc, src, ok := a.Account("h1"); !ok || acc != "btd" || src != "defined" {
		t.Fatalf("defined: %q %q %v", acc, src, ok)
	}
	if _, err := a.Record(context.Background(), "h1", "personal"); err != nil {
		t.Fatal(err)
	}
	if acc, src, ok := a.Account("h1"); !ok || acc != "personal" || src != "cli" {
		t.Fatalf("explicit: %q %q %v", acc, src, ok)
	}
	// The file holds the explicit record, and a new daemon reads it.
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), `"account": "personal"`) {
		t.Fatalf("session-accounts.json %v %s", err, raw)
	}
	again := NewAccounts(path, book, func() time.Time { return t0 })
	if acc, src, ok := again.Account("h1"); !ok || acc != "personal" || src != "cli" {
		t.Fatalf("again: %q %q %v", acc, src, ok)
	}
}

func TestAccountsFromDefined(t *testing.T) {
	book, path := accountsBook(t, claudePatch("s1", "h1", "claude:btd"), claudePatch("s2", "h2", "codex:work"))
	a := NewAccounts(path, book, func() time.Time { return t0 })
	if acc, src, ok := a.Account("h1"); !ok || acc != "btd" || src != "defined" {
		t.Fatalf("h1: %q %q %v", acc, src, ok)
	}
	if acc, src, ok := a.Account("h2"); ok {
		t.Fatalf("a codex account is not a Claude account: %q %q %v", acc, src, ok)
	}
	if acc, src, ok := a.Account("nope"); ok {
		t.Fatalf("an unknown session: %q %q %v", acc, src, ok)
	}
}

func TestAccountsPruneOldRecords(t *testing.T) {
	book, path := accountsBook(t)
	recs := accountsFile{Records: []SessionAccount{
		{Session: "h1", Account: "btd", Source: "cli", At: t0},
		{Session: "h2", Account: "personal", Source: "cli", At: t0.Add(-31 * 24 * time.Hour)},
	}}
	b, err := json.Marshal(recs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	a := NewAccounts(path, book, func() time.Time { return t0 })
	if acc, src, ok := a.Account("h1"); !ok || acc != "btd" || src != "cli" {
		t.Fatalf("h1: %q %q %v", acc, src, ok)
	}
	if acc, src, ok := a.Account("h2"); ok {
		t.Fatalf("a record of 31 days stayed: %q %q %v", acc, src, ok)
	}
}

func TestSessionAccountGetDefined(t *testing.T) {
	book, path := accountsBook(t, claudePatch("s1", "h1", "claude:btd"))
	a := NewAccounts(path, book, func() time.Time { return t0 })
	rec, err := a.Get("h1")
	if err != nil || rec.Account != "btd" || rec.Source != "defined" || !rec.At.Equal(t0) {
		t.Fatalf("defined: %v %+v", err, rec)
	}
	if _, err := a.Get("nope"); err == nil {
		t.Fatal("an unknown session has a record")
	}
}

func TestAccountsRecordWritesTheEvent(t *testing.T) {
	book, path := accountsBook(t)
	events := &memEvents{}
	a := NewAccounts(path, book, func() time.Time { return t0 }).WithEvents(events)
	if _, err := a.Record(context.Background(), "39b71979-1ce9-402b-8a6e-9d2f4c1b7e03", "btd"); err != nil {
		t.Fatal(err)
	}
	rows := events.of(KindSessionAccountSet)
	if len(rows) != 1 || rows[0].ID != "session:39b71979-1ce9-402b-8a6e-9d2f4c1b7e03:account" || rows[0].ActorType != event.ActorHuman || rows[0].Via != "cli" {
		t.Fatalf("rows %+v", rows)
	}
	if !strings.Contains(rows[0].Summary, "Session 39b71979 now holds the Claude account btd") {
		t.Fatalf("summary %q", rows[0].Summary)
	}
	if string(rows[0].Payload) != `{"account":"btd","source":"cli"}` {
		t.Fatalf("payload %s", rows[0].Payload)
	}
}
