package pace_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/oversire/cli/internal/agent"
	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/flow/pace"
	"github.com/oversire/cli/internal/server"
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

// startsRig is a rig with the account pace.GLM ahead, and a Starts on it that gives pace.GLM for each start. A call to home
// has the time limit.
func startsRig(t *testing.T, home fakeHome, limit time.Duration) (rig, *fakeStartAccounts, *pace.Starts) {
	t.Helper()
	r := pace.NewRig(t)
	r.SetAccounts(pace.Acct(pace.GLM, pace.Limits(false, pace.Win(300, 45, 193))))
	r.Book().Page("")
	r.TakeRows()
	accounts := &fakeStartAccounts{account: pace.GLM, found: true}
	return r, accounts, pace.NewStarts(accounts, r.Book(), home, server.PaceHomeReader(&http.Client{Timeout: limit}), r.Events())
}

// member makes the book of the rig a member of a group whose home is mini.
func member(r rig) { r.Book().SetGroup(routesGroup{g: &fleet.Group{Home: "mini"}, me: "mbp"}) }

func askHold(t *testing.T, s *pace.Starts, item string) (pace.PaceHold, bool) {
	t.Helper()
	return s.Hold(context.Background(), item, "codex", "", pace.PaceWorkDelegated)
}

func TestStartsHoldOnHome(t *testing.T) {
	r, accounts, s := startsRig(t, fakeHome{self: true, home: "mini"}, time.Second)
	h, ok := askHold(t, s, "OVERSIRE-12")
	st, _ := r.Book().State(pace.GLM)
	if !ok || h.Account != pace.GLM || h.State != pace.PaceAhead || h.Window != "custom" || h.Text == "" || h.Until == nil || st.Until == nil || !h.Until.Equal(*st.Until) {
		t.Fatalf("hold %+v, %v", h, ok)
	}
	if len(accounts.calls) != 1 || accounts.calls[0] != [3]string{agent.RuntimeOversire, "codex", ""} {
		t.Fatalf("the start asks the account of the oversire runtime: %v", accounts.calls)
	}
	rows := r.TakeRows()
	want := "pace:held:OVERSIRE-12:" + pace.GLM + ":" + strconv.FormatInt(h.Until.Unix(), 10)
	if len(rows) != 1 || rows[0].ID != want || rows[0].Kind != pace.KindPaceHeld || rows[0].Item != "OVERSIRE-12" || rows[0].ActorType != event.ActorSystem ||
		rows[0].Actor != "pace" || rows[0].Via != "daemon" || !rows[0].At.Equal(pace.T0) || rows[0].Summary != "Start of OVERSIRE-12 held: "+h.Text {
		t.Fatalf("rows %+v", rows)
	}
	var p pace.HeldPayload
	if err := json.Unmarshal(rows[0].Payload, &p); err != nil || p.Account != pace.GLM || p.Harness != "opencode" || p.Work != pace.PaceWorkDelegated ||
		p.State != pace.PaceAhead || p.Window != "custom" || p.Until == nil || !p.Until.Equal(*h.Until) {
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
		st := pace.Account(pace.Acct(pace.GLM, pace.Limits(false, pace.Win(300, 80, 193))), pace.DefaultPaceSettings(), "", nil, pace.T0)
		_ = json.NewEncoder(w).Encode(pace.PacePage{Settings: pace.DefaultPaceSettings(), Accounts: []pace.PaceState{st}, Home: "mini", At: pace.T0})
	}))
	t.Cleanup(home.Close)
	// On a member the book has no page: the hold comes from home.
	r, _, s := startsRig(t, fakeHome{base: home.URL, token: "tok", home: "mini"}, 5*time.Second)
	member(r)
	h, ok := askHold(t, s, "oversire-12")
	if !ok || h.Account != pace.GLM || h.State != pace.PaceAtReserve || h.Until == nil || h.Text == "" {
		t.Fatalf("hold %+v, %v", h, ok)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asks) != 1 || asks[0] != "GET /v1/pace?account="+pace.GLM+" Bearer tok" {
		t.Fatalf("home was asked %v", asks)
	}
	rows := r.TakeRows()
	if len(rows) != 1 || rows[0].ID != "pace:held:OVERSIRE-12:"+pace.GLM+":"+strconv.FormatInt(h.Until.Unix(), 10) || rows[0].Summary != "Start of OVERSIRE-12 held: "+h.Text {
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
			r, _, s := startsRig(t, fakeHome{base: home.URL, token: "tok", home: "mini"}, 100*time.Millisecond)
			member(r)
			h, ok := askHold(t, s, "OVERSIRE-12")
			want := "OverSire cannot read the pace from home mini. New automatic starts on this account wait."
			if !ok || h.Account != pace.GLM || h.State != pace.PaceFailed || h.Until != nil || h.Text != want {
				t.Fatalf("hold %+v, %v", h, ok)
			}
			rows := r.TakeRows()
			if len(rows) != 1 || rows[0].ID != "pace:held:OVERSIRE-12:"+pace.GLM+":-" || rows[0].Summary != "Start of OVERSIRE-12 held: "+want {
				t.Fatalf("rows %+v", rows)
			}
			var p pace.HeldPayload
			if err := json.Unmarshal(rows[0].Payload, &p); err != nil || p.State != pace.PaceFailed || p.Until != nil {
				t.Fatalf("payload %s: %v (%+v)", rows[0].Payload, err, p)
			}
		})
	}
}

func TestStartsGoForAnAccountWithNoQuota(t *testing.T) {
	r, accounts, s := startsRig(t, fakeHome{self: true}, time.Second)
	// No quota numbers: the account is unread, so the pace holds nothing.
	r.SetAccounts(agent.AgentAccount{ID: pace.GLM, Harness: "opencode", Machines: []string{"mbp"}, ReadAt: pace.T0, Source: agent.AgentSourceProbe})
	if h, ok := askHold(t, s, "OVERSIRE-12"); ok || h.Text != "" {
		t.Fatalf("an unread account holds: %+v, %v", h, ok)
	}
	// The settings do not hold delegated work.
	r.SetAccounts(pace.Acct(pace.GLM, pace.Limits(false, pace.Win(300, 45, 193))))
	settings := r.Settings().Get()
	settings.Applies.Delegated = false
	if _, err := r.Settings().Put(settings, "cli"); err != nil {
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
	if rows := r.TakeRows(); len(rows) != 0 {
		t.Fatalf("a start that goes writes no row: %+v", rows)
	}
}

func TestStartsWriteOneHeldRow(t *testing.T) {
	r, _, s := startsRig(t, fakeHome{self: true}, time.Second)
	cat, err := event.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := askHold(t, s, "OVERSIRE-12"); !ok {
		t.Fatal("the account is ahead: the start holds")
	}
	rows := r.TakeRows()
	if len(rows) != 1 || len(cat.Problems(rows[0])) > 0 {
		t.Fatalf("rows %+v, %v", rows, cat.Problems(rows[0]))
	}
	// The same hold gives the same id, so the events table keeps one row.
	if _, ok := askHold(t, s, "OVERSIRE-12"); !ok {
		t.Fatal("the account is still ahead")
	}
	if again := r.TakeRows(); len(again) != 1 || again[0].ID != rows[0].ID {
		t.Fatalf("rows %+v", again)
	}
}
