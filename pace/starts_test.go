package pace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

// fakeStartAccounts gives one account for each start, and keeps the asks.
type fakeStartAccounts struct {
	account string
	found   bool
	calls   [][3]string
}

func (f *fakeStartAccounts) StartAccount(runtime, harness, defined string) (string, bool) {
	f.calls = append(f.calls, [3]string{runtime, harness, defined})
	return f.account, f.found
}

// fakeHome is the group: home, or a member with a base URL and a token.
type fakeHome struct {
	base, token, home string
	self              bool
}

func (f fakeHome) MirrorHome() (string, string, bool) { return f.base, f.token, f.self }
func (f fakeHome) Info() (string, string)             { return "g1", f.home }

// startsRig is a rig with the account glm ahead, and a Starts on it that gives glm for each start.
func startsRig(t *testing.T, home fakeHome) (*rig, *fakeStartAccounts, *Starts) {
	t.Helper()
	r := newRig(t)
	r.acc.page.Accounts = []wire.AgentAccount{acct(glm, limits(false, win(300, 45, 193)))}
	r.book.Page("")
	r.ev.take()
	accounts := &fakeStartAccounts{account: glm, found: true}
	return r, accounts, NewStarts(accounts, r.book, home, &http.Client{Timeout: 5 * time.Second}, r.ev)
}

// member makes the book of the rig a member of a group whose home is mini.
func member(r *rig) { r.book.group = routesGroup{g: &wire.Group{Home: "mini"}, me: "mbp"} }

func askHold(t *testing.T, s *Starts, item string) (wire.PaceHold, bool) {
	t.Helper()
	return s.Hold(context.Background(), item, "codex", "", wire.PaceWorkDelegated)
}

func TestStartsHoldOnHome(t *testing.T) {
	r, accounts, s := startsRig(t, fakeHome{self: true, home: "mini"})
	h, ok := askHold(t, s, "OVERSIRE-12")
	st, _ := r.book.State(glm)
	if !ok || h.Account != glm || h.State != wire.PaceAhead || h.Window != "custom" || h.Text == "" || h.Until == nil || st.Until == nil || !h.Until.Equal(*st.Until) {
		t.Fatalf("hold %+v, %v", h, ok)
	}
	if len(accounts.calls) != 1 || accounts.calls[0] != [3]string{wire.RuntimeOversire, "codex", ""} {
		t.Fatalf("the start asks the account of the oversire runtime: %v", accounts.calls)
	}
	rows := r.ev.take()
	want := "pace:held:OVERSIRE-12:" + glm + ":" + strconv.FormatInt(h.Until.Unix(), 10)
	if len(rows) != 1 || rows[0].ID != want || rows[0].Kind != wire.KindPaceHeld || rows[0].Item != "OVERSIRE-12" || rows[0].ActorType != wire.ActorSystem ||
		rows[0].Actor != "pace" || rows[0].Via != "daemon" || !rows[0].At.Equal(t0) || rows[0].Summary != "Start of OVERSIRE-12 held: "+h.Text {
		t.Fatalf("rows %+v", rows)
	}
	var p heldPayload
	if err := json.Unmarshal(rows[0].Payload, &p); err != nil || p.Account != glm || p.Harness != "opencode" || p.Work != wire.PaceWorkDelegated ||
		p.State != wire.PaceAhead || p.Window != "custom" || p.Until == nil || !p.Until.Equal(*h.Until) {
		t.Fatalf("payload %s: %v (%+v)", rows[0].Payload, err, p)
	}
}

func TestStartsAskHomeFromAMember(t *testing.T) {
	var mu sync.Mutex
	var asks []string
	home := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		asks = append(asks, req.Method+" "+req.URL.String()+" "+req.Header.Get("Authorization"))
		mu.Unlock()
		st := Account(acct(glm, limits(false, win(300, 80, 193))), wire.DefaultPaceSettings(), "", nil, t0)
		json.NewEncoder(w).Encode(wire.PacePage{Settings: wire.DefaultPaceSettings(), Accounts: []wire.PaceState{st}, Home: "mini", At: t0})
	}))
	t.Cleanup(home.Close)
	// On a member the book has no page: the hold comes from home.
	r, _, s := startsRig(t, fakeHome{base: home.URL, token: "tok", home: "mini"})
	member(r)
	h, ok := askHold(t, s, "oversire-12")
	if !ok || h.Account != glm || h.State != wire.PaceAtReserve || h.Until == nil || h.Text == "" {
		t.Fatalf("hold %+v, %v", h, ok)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asks) != 1 || asks[0] != "GET /v1/pace?account="+glm+" Bearer tok" {
		t.Fatalf("home was asked %v", asks)
	}
	rows := r.ev.take()
	if len(rows) != 1 || rows[0].ID != "pace:held:OVERSIRE-12:"+glm+":"+strconv.FormatInt(h.Until.Unix(), 10) || rows[0].Summary != "Start of OVERSIRE-12 held: "+h.Text {
		t.Fatalf("the member writes the row: %+v", rows)
	}
}

func TestStartsHoldWhenHomeDoesNotAnswer(t *testing.T) {
	for name, answer := range map[string]http.HandlerFunc{
		"no answer": func(w http.ResponseWriter, req *http.Request) { <-req.Context().Done() },
		"a bad code": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		},
		"a bad body": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"settings":`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := httptest.NewServer(answer)
			t.Cleanup(home.Close)
			r, _, s := startsRig(t, fakeHome{base: home.URL, token: "tok", home: "mini"})
			s.client = &http.Client{Timeout: 100 * time.Millisecond}
			member(r)
			h, ok := askHold(t, s, "OVERSIRE-12")
			want := "OverSire cannot read the pace from home mini. New automatic starts on this account wait."
			if !ok || h.Account != glm || h.State != wire.PaceFailed || h.Until != nil || h.Text != want {
				t.Fatalf("hold %+v, %v", h, ok)
			}
			rows := r.ev.take()
			if len(rows) != 1 || rows[0].ID != "pace:held:OVERSIRE-12:"+glm+":-" || rows[0].Summary != "Start of OVERSIRE-12 held: "+want {
				t.Fatalf("rows %+v", rows)
			}
			var p heldPayload
			if err := json.Unmarshal(rows[0].Payload, &p); err != nil || p.State != wire.PaceFailed || p.Until != nil {
				t.Fatalf("payload %s: %v (%+v)", rows[0].Payload, err, p)
			}
		})
	}
}

func TestStartsGoForAnAccountWithNoQuota(t *testing.T) {
	r, accounts, s := startsRig(t, fakeHome{self: true})
	// No quota numbers: the account is unread, so the pace holds nothing.
	r.acc.page.Accounts = []wire.AgentAccount{{ID: glm, Harness: "opencode", Machines: []string{"mbp"}, ReadAt: t0, Source: wire.AgentSourceProbe}}
	if h, ok := askHold(t, s, "OVERSIRE-12"); ok || h.Text != "" {
		t.Fatalf("an unread account holds: %+v, %v", h, ok)
	}
	// The settings do not hold delegated work.
	r.acc.page.Accounts = []wire.AgentAccount{acct(glm, limits(false, win(300, 45, 193)))}
	settings := r.settings.Get()
	settings.Applies.Delegated = false
	if _, err := r.settings.Put(settings, "cli"); err != nil {
		t.Fatal(err)
	}
	if h, ok := askHold(t, s, "OVERSIRE-12"); ok {
		t.Fatalf("the settings do not hold delegated work: %+v", h)
	}
	// No account for the start: it is not paced, and the book is not asked.
	accounts.found = false
	if h, ok := askHold(t, s, "OVERSIRE-12"); ok || h.Text != "" {
		t.Fatalf("a start with no account holds: %+v, %v", h, ok)
	}
	if rows := r.ev.take(); len(rows) != 0 {
		t.Fatalf("a start that goes writes no row: %+v", rows)
	}
}

func TestStartsWriteOneHeldRow(t *testing.T) {
	r, _, s := startsRig(t, fakeHome{self: true})
	cat, err := wire.LoadEventCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := askHold(t, s, "OVERSIRE-12"); !ok {
		t.Fatal("the account is ahead: the start holds")
	}
	rows := r.ev.take()
	if len(rows) != 1 || len(cat.Problems(rows[0])) > 0 {
		t.Fatalf("rows %+v, %v", rows, cat.Problems(rows[0]))
	}
	// The same hold gives the same id, so the events table keeps one row.
	if _, ok := askHold(t, s, "OVERSIRE-12"); !ok {
		t.Fatal("the account is still ahead")
	}
	if again := r.ev.take(); len(again) != 1 || again[0].ID != rows[0].ID {
		t.Fatalf("rows %+v", again)
	}
}
