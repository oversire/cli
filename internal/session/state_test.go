package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMoveState(t *testing.T) {
	files := map[string]string{
		"sessions.json": `{"sessions":[
			{"id":"s1","machine":"old","runtime":"orca","harness":"claude","harness_session":"h1","state":"waiting","sources":["orca"],"prompt":"fix the test","state_since":"2026-10-22T12:00:00Z"},
			{"id":"s2","machine":"old","harness":"codex","state":"done","sources":["hook"],"state_since":"2026-10-22T12:00:00Z"},
			{"id":""}]}`,
		"session-accounts.json": `{"records":[{"session":"h1","account":"personal","source":"cli","at":"2026-10-22T12:00:00Z"},{"session":""}]}`,
	}
	cases := []struct {
		name     string
		files    map[string]string
		sessions int
		account  string
	}{
		{"old files", files, 2, "personal"},
		{"no old file", nil, 0, ""},
		{"damaged files", map[string]string{"sessions.json": "{", "session-accounts.json": "{"}, 0, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			data, db := t.TempDir(), openDB(t)
			write := func() {
				for name, body := range c.files {
					if err := os.WriteFile(filepath.Join(data, name), []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			start := func() (*Book, *Accounts) {
				if err := MoveState(t.Context(), data, db); err != nil {
					t.Fatal(err)
				}
				b, _ := keptBook(t, db)
				return b, keptAccounts(t, db, b)
			}
			write()
			b, a := start()
			if got := b.All(); len(got) != c.sessions {
				t.Fatalf("sessions %+v", got)
			}
			if account, _, _ := a.Account("h1"); account != c.account {
				t.Fatalf("account %q", account)
			}
			if c.sessions == 0 {
				return
			}
			if s, _ := b.Get("s1"); s.Machine != "mini" || s.State != PhaseWaiting || s.Prompt != "fix the test" {
				t.Fatalf("session %+v", s)
			}
			// A second start copies nothing: a change of the old files does not show.
			c.files = map[string]string{"sessions.json": `{"sessions":[{"id":"s3"}]}`,
				"session-accounts.json": `{"records":[{"session":"h1","account":"other","source":"cli","at":"2026-10-22T12:00:00Z"}]}`}
			write()
			b, a = start()
			if _, ok := b.Get("s3"); ok || len(b.All()) != c.sessions {
				t.Fatalf("the second start copied: %+v", b.All())
			}
			if account, _, _ := a.Account("h1"); account != c.account {
				t.Fatalf("account after the second start %q", account)
			}
		})
	}
}
