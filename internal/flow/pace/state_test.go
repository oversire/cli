package pace

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/session"
)

func TestMoveState(t *testing.T) {
	data, config, db := t.TempDir(), t.TempDir(), testDB(t)
	move := func() (*Store, *Book, *Registry) {
		t.Helper()
		if err := MoveState(t.Context(), data, config, db); err != nil {
			t.Fatal(err)
		}
		clock := func() time.Time { return t0 }
		settings := NewStore(db, clock)
		accounts := &fakeAccounts{reach: func(_, _ string, _ float64) *time.Time { return nil }}
		accounts.page.Accounts = []agent.AgentAccount{acct(glm, limits(false, win(300, 32, 193)))}
		book := NewBook(BookOptions{Settings: settings, Accounts: accounts, DB: db, Clock: clock})
		return settings, book, NewRegistry(newModel(), db, session.NewBook("mbp", nil, clock), nil, nil, clock)
	}
	settings, book, reg := move()
	if s := settings.Get(); s.Revision != 0 || len(reg.Entries(t0)) != 0 || book.Page("").Accounts[0].State != PaceOnPace {
		t.Fatalf("no old file gives an empty state: %+v", s)
	}
	db = testDB(t)

	write := func(folder, name, body string) {
		t.Helper()
		file := filepath.Join(folder, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(body), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	since := t0.Add(-time.Hour)
	write(config, "pace.json", `{"revision":3,"on":true,"reserve":{"fiveHour":20,"week":10,"month":10},"margin":5,"atReserve":"hold","wake":"pace","applies":{"runs":true,"autopilot":false,"delegated":true}}`)
	write(data, "pace-state.json", `{"version":1,"last":{"`+glm+`":{"state":"ahead","window":"custom","since":"`+since.Format(time.RFC3339)+`"}}}`)
	write(data, "pace/registry.json", `{"version":1,"entries":[{"id":"cli:s1","kind":"session","harness":"claude","book":"cli:s1","registered":"2026-12-21T09:00:00Z","seen":"2026-12-21T09:00:00Z"}]}`)

	check := func(step string, revision int) {
		t.Helper()
		settings, book, reg := move()
		if s := settings.Get(); s.Revision != revision || s.AtReserve != PaceAtReserveHold || s.Applies.Autopilot {
			t.Fatalf("%s: settings %+v", step, s)
		}
		// 32% is in the margin: the account stays ahead only with the old state, since the old time.
		if st := book.Page("").Accounts[0]; st.State != PaceAhead || !st.Since.Equal(since) {
			t.Fatalf("%s: book %+v", step, st)
		}
		if got := entryIDs(reg.Entries(t0)); !slices.Equal(got, []string{"cli:s1"}) {
			t.Fatalf("%s: registry %v", step, got)
		}
	}
	check("first start", 3)

	next, _, _ := move()
	if _, err := next.Put(next.Get(), "cli"); err != nil {
		t.Fatal(err)
	}
	write(config, "pace.json", `{`)
	write(data, "pace-state.json", `{`)
	write(data, "pace/registry.json", `{`)
	check("a second start copies nothing", 4)
}
