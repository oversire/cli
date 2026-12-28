package pace

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/session"
)

type fakeAccounts struct {
	page  agent.AgentAccountsPage
	reach func(account, ref string, target float64) *time.Time
}

func (f *fakeAccounts) Page() agent.AgentAccountsPage { return f.page }

func (f *fakeAccounts) ReachAt(account, ref string, target float64) *time.Time {
	return f.reach(account, ref, target)
}

type fakeEvents struct{ rows []event.Draft }

func (f *fakeEvents) AddFor(_ context.Context, _ session.DaemonSession, d event.Draft) {
	f.rows = append(f.rows, d)
}

func (f *fakeEvents) take() []event.Draft {
	rows := f.rows
	f.rows = nil
	return rows
}

type rig struct {
	acc      *fakeAccounts
	ev       *fakeEvents
	now      time.Time
	settings *Store
	book     *Book
	db       *store.DB
}

func testDB(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "core.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{acc: &fakeAccounts{}, ev: &fakeEvents{}, now: t0}
	r.acc.reach = func(_, _ string, _ float64) *time.Time { return nil }
	r.db = testDB(t)
	r.settings = NewStore(r.db, func() time.Time { return r.now })
	r.open()
	return r
}

// open makes the book of the rig. A second call is a restart on the same database.
func (r *rig) open() {
	r.book = NewBook(BookOptions{Settings: r.settings, Accounts: r.acc, Events: r.ev, DB: r.db,
		Machine: func() string { return "mini" }, Clock: func() time.Time { return r.now }})
}

// signaled is true when the watch has a signal now.
func signaled(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func TestBookWritesOneChangedRowPerChange(t *testing.T) {
	r := newRig(t)
	r.acc.page.Accounts = []agent.AgentAccount{acct(glm, limits(false, win(300, 20, 193)))}
	r.book.Page("")
	if rows := r.ev.take(); len(rows) != 0 {
		t.Fatalf("the first sight writes no row: %+v", rows)
	}
	st, ok := r.book.State(glm)
	if !ok || st.State != PaceOnPace || st.Since == nil || !st.Since.Equal(t0) || st.Reserve != DefaultPaceSettings().Reserve {
		t.Fatalf("state %+v, %v", st, ok)
	}
	r.acc.page.Accounts[0] = acct(glm, limits(false, win(300, 45, 193)))
	if page := r.book.Page(""); page.Home != "mini" || len(page.Accounts) != 1 || page.Accounts[0].State != PaceAhead {
		t.Fatalf("page %+v", page)
	}
	rows := r.ev.take()
	want := "pace:" + glm + ":ahead:" + strconv.FormatInt(t0.Unix(), 10)
	if len(rows) != 1 || rows[0].ID != want || rows[0].Kind != "pace.changed" || rows[0].ActorType != event.ActorSystem ||
		rows[0].Actor != "pace" || rows[0].Via != "daemon" || !rows[0].At.Equal(t0) {
		t.Fatalf("rows %+v", rows)
	}
	var p changedPayload
	if err := json.Unmarshal(rows[0].Payload, &p); err != nil || p.Account != glm || p.Harness != "opencode" || p.Plan != "glm-coding-max" ||
		p.From != PaceOnPace || p.To != PaceAhead || p.Window != "custom" || p.UsedPercent == nil || *p.UsedPercent != 45 || p.Line == nil {
		t.Fatalf("payload %s: %v (%+v)", rows[0].Payload, err, p)
	}
	if h, ok := r.book.Hold(glm, PaceWorkRun); !ok || h.State != PaceAhead || h.Text == "" {
		t.Fatalf("hold %+v, %v", h, ok)
	}
	if _, ok := r.book.Hold("codex-4b8d0e6f1a2c9e7d5b31", PaceWorkRun); ok {
		t.Fatal("an unknown account holds nothing")
	}
	r.book.Page("")
	if rows := r.ev.take(); len(rows) != 0 {
		t.Fatalf("the same state writes no row: %+v", rows)
	}
}

// stop runs the book to its end: Run saves the states before it returns.
func (r *rig) stop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.book.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestPageDuringAWrite reads the page of an account with a new state while the writer of core.db is busy.
func TestPageDuringAWrite(t *testing.T) {
	r := newRig(t)
	r.acc.page.Accounts = []agent.AgentAccount{acct(glm, limits(false, win(300, 45, 193)))}
	read := make(chan PacePage, 1)
	err := r.db.Tx(t.Context(), func(*store.Tx) error {
		go func() { read <- r.book.Page("") }()
		select {
		case p := <-read:
			if len(p.Accounts) != 1 {
				t.Errorf("page %+v", p)
			}
		case <-time.After(30 * time.Second):
			t.Error("the page waits for the write")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestBookKeepsTheLastStateOverARestart(t *testing.T) {
	r := newRig(t)
	r.acc.page.Accounts = []agent.AgentAccount{acct(glm, limits(false, win(300, 45, 193)))}
	r.stop(t)
	r.ev.take()
	r.now = t0.Add(time.Minute)
	r.open()
	if page := r.book.Page(""); len(page.Accounts) != 1 {
		t.Fatalf("page %+v", page)
	}
	if rows := r.ev.take(); len(rows) != 0 {
		t.Fatalf("a restart on the same state writes no row: %+v", rows)
	}
	if st, _ := r.book.State(glm); st.Since == nil || !st.Since.Equal(t0) {
		t.Fatalf("the time of the state is kept: %v", st.Since)
	}
	// The account was ahead: 32% is between the line (28.8) and the margin, so it stays ahead.
	r.acc.page.Accounts[0] = acct(glm, limits(false, win(300, 32, 193)))
	if page := r.book.Page(""); page.Accounts[0].State != PaceAhead || len(r.ev.take()) != 0 {
		t.Fatalf("hysteresis: %+v", page.Accounts[0])
	}
	// An account that is gone leaves the state.
	r.acc.page.Accounts = nil
	r.book.Page("")
	if _, ok := r.book.State(glm); ok {
		t.Fatal("the state of a gone account is dropped")
	}
}

func TestBookWatchSignalsAChange(t *testing.T) {
	r := newRig(t)
	ch, stop := r.book.Watch()
	defer stop()
	r.acc.page.Accounts = []agent.AgentAccount{acct(glm, limits(false, win(300, 20, 193)))}
	r.book.Page("")
	if signaled(ch) {
		t.Fatal("the first sight signals nothing")
	}
	s := r.settings.Get()
	s.On = false
	if _, err := r.settings.Put(s, "cli"); err != nil {
		t.Fatal(err)
	}
	if !signaled(ch) {
		t.Fatal("a Put signals the watch")
	}
	if signaled(ch) {
		t.Fatal("one Put gives one signal")
	}
	s = r.settings.Get()
	s.On = true
	if _, err := r.settings.Put(s, "cli"); err != nil {
		t.Fatal(err)
	}
	if !signaled(ch) {
		t.Fatal("a second Put signals the watch")
	}
	r.acc.page.Accounts[0] = acct(glm, limits(false, win(300, 45, 193)))
	r.book.Page("")
	if !signaled(ch) {
		t.Fatal("a change of state signals the watch")
	}
	r.book.Page("")
	if signaled(ch) {
		t.Fatal("the same state signals nothing")
	}
	stop()
	r.acc.page.Accounts[0] = acct(glm, limits(false, win(300, 20, 193)))
	r.book.Page("")
	if signaled(ch) {
		t.Fatal("a stopped watch gets no signal")
	}
}
