package fleet_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
)

// fakeTaker records the calls of POST /v1/group/take-home.
type fakeTaker struct {
	base, token string
	records     int
	offline     bool
	err         error
	calls       int
}

// The bodies of the routes, as a client reads them.
type (
	errorBody    struct{ Error, Status string }
	homeRefusal  struct{ Error, Home string }
	homeMove     = fleet.HomeMove
	homeRecovery = fleet.HomeRecovery
)

func (f *fakeTaker) TakeHome(_ context.Context, base, token string) (int, bool, error) {
	f.calls++
	f.base, f.token = base, token
	return f.records, f.offline, f.err
}

// ticketsTaker is a required taker of a machine that has tickets.
type ticketsTaker struct {
	fakeTaker
	released int
}

func (*ticketsTaker) Feature(context.Context) (string, error) { return featureTickets, nil }

func (f *ticketsTaker) Release() { f.released++ }

// postHome posts machine to /v1/group/home on n, as the CLI does. It gives the status and the body.
func postHome(t *testing.T, n *node, machine string) (int, []byte) {
	t.Helper()
	resp, err := http.Post(n.loop.URL+"/v1/group/home", "application/json", strings.NewReader(`{"machine":"`+machine+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

func TestMoveHomeOnlyOnTheHome(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	before := b.group(t)
	taker := &fakeTaker{records: 3}
	b.syncer.WithHomeTaker(taker)

	code, body := postHome(t, b, "a")
	var e homeRefusal
	if code != http.StatusConflict || json.Unmarshal(body, &e) != nil || e != (homeRefusal{Error: "Only a can change the home.", Home: "a"}) {
		t.Fatalf("a member changes the home: %d %s", code, body)
	}
	if g := b.group(t); g.Version != before.Version || !fleet.SameContent(g, before) || a.group(t).Home != "a" || taker.calls != 0 {
		t.Fatalf("the roster changed: v%d to v%d, home a %s, taker %+v", before.Version, g.Version, a.group(t).Home, taker)
	}

	// While changes wait for their tracker, the home does not move to another machine.
	const why = "1 change is not at the tracker yet."
	a.syncer.Unsent = func() string { return why }
	code, body = postHome(t, a, "b")
	if code != http.StatusConflict || json.Unmarshal(body, &e) != nil || e != (homeRefusal{Error: why, Home: "a"}) ||
		a.group(t).Home != "a" || taker.calls != 0 {
		t.Fatalf("a move with unsent changes: %d %s, taker %+v", code, body, taker)
	}
	if code, body = postHome(t, a, "a"); code != http.StatusOK {
		t.Fatalf("a move to the home itself: %d %s", code, body)
	}
}

func TestMoveHomeOrdersTheCopy(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	ctx := t.Context()
	taker := &fakeTaker{err: errors.New("boom")}
	b.syncer.WithHomeTaker(taker)

	// A failed copy on the new home stops the move.
	code, body := postHome(t, a, "b")
	var e errorBody
	if code != http.StatusBadGateway || json.Unmarshal(body, &e) != nil || e.Error != "group: copy the state of a: boom" || a.group(t).Home != "a" {
		t.Fatalf("a failed copy must stop the move: %d %s %s", code, body, a.group(t).Home)
	}

	// The home asks the new home to copy the stores. Then it moves.
	*taker = fakeTaker{records: 3}
	code, body = postHome(t, a, "b")
	var out homeMove
	if code != http.StatusOK || json.Unmarshal(body, &out) != nil || out != (homeMove{OK: true, Records: 3}) || a.group(t).Home != "b" {
		t.Fatalf("%d %s: %s", code, body, a.group(t).Home)
	}
	if taker.base != "http://"+a.addr() || taker.token == "" {
		t.Fatalf("the taker on b ran with %+v", taker)
	}
	rounds(ctx, 1, b)
	converged(t, a, b)
	if b.group(t).Home != "b" {
		t.Fatal("the new home did not pull the move:", b.group(t).Home)
	}

	// The other way: the home that moved away copies when the new home orders it.
	other := &fakeTaker{records: 5}
	a.syncer.WithHomeTaker(other)
	code, body = postHome(t, b, "a")
	if code != http.StatusOK || json.Unmarshal(body, &out) != nil || out != (homeMove{OK: true, Records: 5}) || b.group(t).Home != "a" {
		t.Fatalf("%d %s: %s", code, body, b.group(t).Home)
	}
	if other.base != "http://"+b.addr() || taker.calls != 1 {
		t.Fatalf("the taker on a: %+v", other)
	}

	// A taker that finds its old home offline goes on: the answer tells it.
	rounds(ctx, 2, a, b)
	converged(t, a, b)
	*taker = fakeTaker{offline: true}
	code, body = postHome(t, a, "b")
	if code != http.StatusOK || json.Unmarshal(body, &out) != nil || !out.Offline || a.group(t).Home != "b" {
		t.Fatalf("%d %s: %s", code, body, a.group(t).Home)
	}
}

// A Windows machine refuses the move and the recovery, before a copy and before the probe of the old home.
func TestWindowsCannotBeTheHome(t *testing.T) {
	for _, tc := range []struct {
		os      string
		recover string
		move    int
		home    string
	}{
		{os: "windows", recover: fleet.NoWindowsHome, move: http.StatusBadGateway, home: "a"},
		{os: "linux", recover: "a answers. Use Make home on a.", move: http.StatusOK, home: "b"},
		{os: "darwin", recover: "a answers. Use Make home on a.", move: http.StatusOK, home: "b"},
	} {
		t.Run(tc.os, func(t *testing.T) {
			clock := newClock()
			a, b := newNode(t, "a", clock), newNode(t, "b", clock)
			join(t, a, b)
			taker := &fakeTaker{}
			b.syncer.WithOS(tc.os).WithHomeTaker(taker)

			code, body := postRecover(t, b, "a", true)
			var e errorBody
			if code != http.StatusConflict || json.Unmarshal(body, &e) != nil || e.Error != tc.recover {
				t.Fatalf("recover: %d %s", code, body)
			}
			code, body = postHome(t, a, "b")
			e = errorBody{}
			_ = json.Unmarshal(body, &e)
			refused := tc.move != http.StatusOK
			if code != tc.move || refused && e.Error != fleet.NoWindowsHome || a.group(t).Home != tc.home || (taker.calls == 0) != refused {
				t.Fatalf("move: %d %s: home %s, %d copies", code, body, a.group(t).Home, taker.calls)
			}
		})
	}
}

func TestMoveHomeStopsWhenTheNewHomeDoesNotAnswer(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	b.net.Close()

	code, body := postHome(t, a, "b")
	var e errorBody
	if code != http.StatusBadGateway || json.Unmarshal(body, &e) != nil || e.Error != "b does not answer. The home does not change." || a.group(t).Home != "a" {
		t.Fatalf("%d %s: %s", code, body, a.group(t).Home)
	}
}

// An old daemon answers whoami. Before OVERSIRE-1022 it has no POST /v1/group/take-home. Before OVERSIRE-1256 it has
// the route, but its copy refuses the newest collections.
func TestMoveHomeStopsAtAnOldDaemon(t *testing.T) {
	for name, c := range map[string]struct {
		features []string
		takes    bool // the daemon has the route
		tickets  bool // the old home has tickets
	}{
		"no take-home route": {features: []string{fleet.FeatureActions}},
		"no feature actions": {takes: true},
		"no feature tickets": {features: []string{fleet.FeatureActions}, takes: true, tickets: true},
	} {
		t.Run(name, func(t *testing.T) {
			clock := newClock()
			a, b := newNode(t, "a", clock), newNode(t, "b", clock)
			join(t, a, b)
			if c.tickets {
				a.syncer.WithRequiredTaker(&ticketsTaker{})
			}
			id, home := b.store.Info()
			addr := b.net.Listener.Addr().String()
			b.net.Close()
			var taken atomic.Bool
			old := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/v1/whoami":
					webserver.WriteJSON(w, http.StatusOK, daemonInfo{Machine: "b", Group: id, Home: home, Features: c.features})
				case r.URL.Path == "/v1/group/take-home" && c.takes:
					taken.Store(true)
					webserver.WriteJSON(w, http.StatusOK, homeMove{OK: true})
				default:
					http.NotFound(w, r)
				}
			}))
			l, err := net.Listen("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			old.Listener = l
			old.Start()
			t.Cleanup(old.Close)

			code, body := postHome(t, a, "b")
			var e errorBody
			if code != http.StatusBadGateway || json.Unmarshal(body, &e) != nil || e.Error != "b runs an old oversire. Update it, then make it the home." ||
				a.group(t).Home != "a" || taken.Load() {
				t.Fatalf("%d %s: %s, taken %v", code, body, a.group(t).Home, taken.Load())
			}
		})
	}
}

func TestMoveHomeWritesARow(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	rows := &fakeRows{}
	a.syncer.Rows, b.syncer.Rows = rows, rows
	taker := &fakeTaker{records: 3}
	b.syncer.WithHomeTaker(taker)

	// A POST for the current home writes no row.
	if code, body := postHome(t, a, "a"); code != http.StatusOK || len(rows.all()) != 0 {
		t.Fatalf("%d %s: %d rows", code, body, len(rows.all()))
	}

	if code, body := postHome(t, a, "b"); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	id, _ := a.store.Info()
	got := rows.all()
	if len(got) != 1 {
		t.Fatalf("%d rows", len(got))
	}
	d := got[0]
	var pl fleet.HomeMovedPayload
	_ = json.Unmarshal(d.Payload, &pl)
	if d.ID != fmt.Sprintf("group:%s:home:%d", id, clock.Now().UnixMilli()) || d.Kind != fleet.KindGroupHomeChanged || !d.At.Equal(clock.Now()) ||
		pl != (fleet.HomeMovedPayload{From: "a", To: "b", Records: 3}) || d.Summary != "Home moved from a to b: 3 records moved" ||
		d.ActorType != event.ActorHuman || d.Via != "cli" {
		t.Fatalf("%+v %s", d, d.Payload)
	}

	// A move with no record has no count in the summary. b is the home after it pulls the roster.
	clock.Add(time.Second)
	rounds(t.Context(), 2, a, b)
	a.syncer.WithHomeTaker(&fakeTaker{})
	if code, body := postHome(t, b, "a"); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if got = rows.all(); len(got) != 2 {
		t.Fatalf("%d rows", len(got))
	}
	if d = got[1]; d.Summary != "Home moved from b to a" || d.ID == got[0].ID {
		t.Fatalf("%+v", d)
	}
}

// postRecover posts to /v1/group/recover-home on n, as the CLI does. It gives the status and the body.
func postRecover(t *testing.T, n *node, from string, force bool) (int, []byte) {
	t.Helper()
	resp, err := http.Post(n.loop.URL+"/v1/group/recover-home", "application/json",
		strings.NewReader(fmt.Sprintf(`{"from":%q,"force":%t}`, from, force)))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

func TestRecoverHomeRefusesWhenHomeAnswers(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	b.store.Seen("a")
	clock.Add(time.Hour)
	before := b.group(t)
	taker := &fakeTaker{}
	b.syncer.WithHomeTaker(taker)

	code, body := postRecover(t, b, "a", false)
	var e homeRefusal
	if code != http.StatusConflict || json.Unmarshal(body, &e) != nil || e != (homeRefusal{Error: "a answers. Use Make home on a.", Home: "a"}) {
		t.Fatalf("a answers: %d %s", code, body)
	}
	if g := b.group(t); g.Version != before.Version || !fleet.SameContent(g, before) || taker.calls != 0 {
		t.Fatalf("the roster changed: %+v, taker %+v", g, taker)
	}
}

func TestRecoverHomeWaits15Min(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	a.net.Close()
	b.store.Seen("a")
	clock.Add(5 * time.Minute)
	rows := &fakeRows{}
	b.syncer.Rows = rows

	// The old home was seen 5 min ago: the recovery waits.
	code, body := postRecover(t, b, "a", false)
	var e homeRefusal
	if code != http.StatusConflict || json.Unmarshal(body, &e) != nil ||
		e != (homeRefusal{Error: "a was seen 5 min ago. Wait 10 min more, or use --force.", Home: "a"}) {
		t.Fatalf("%d %s", code, body)
	}
	if g := b.group(t); g.Home != "a" || len(rows.all()) != 0 {
		t.Fatalf("home %s, %d rows", g.Home, len(rows.all()))
	}

	// With force, the recovery goes on now.
	var out homeRecovery
	code, body = postRecover(t, b, "a", true)
	if code != http.StatusOK || json.Unmarshal(body, &out) != nil || out != (homeRecovery{OK: true, SilentSeconds: 300}) {
		t.Fatalf("%d %s", code, body)
	}
	got := rows.all()
	if len(got) != 1 {
		t.Fatalf("%d rows", len(got))
	}
	var pl fleet.HomeRecoveredPayload
	_ = json.Unmarshal(got[0].Payload, &pl)
	if pl != (fleet.HomeRecoveredPayload{From: "a", To: "b", SilentSeconds: 300, Forced: true}) || got[0].Summary != "b is the home; a was offline for 5 min" {
		t.Fatalf("%+v %s", got[0], got[0].Payload)
	}
}

// sinceSeen wants a last seen time and recoverSilence. Force goes past each.
func TestSinceSeen(t *testing.T) {
	clock := newClock()
	n := newNode(t, "a", clock)
	seen := clock.Now().Add(-fleet.RecoverSilence + time.Minute)
	cases := []struct {
		name   string
		m      fleet.GroupMember
		force  bool
		msg    string
		silent time.Duration
	}{
		{"never seen", fleet.GroupMember{Machine: "mbp"}, false,
			"mbp was never seen by this machine. Wait, or use --force if mbp is lost.", 0},
		{"never seen, force", fleet.GroupMember{Machine: "mbp"}, true, "", 0},
		{"seen too recently", fleet.GroupMember{Machine: "mbp", LastSeen: &seen}, false,
			"mbp was seen 14 min ago. Wait 1 min more, or use --force.", fleet.RecoverSilence - time.Minute},
		{"seen too recently, force", fleet.GroupMember{Machine: "mbp", LastSeen: &seen}, true, "", fleet.RecoverSilence - time.Minute},
	}
	for _, c := range cases {
		silent, msg := n.syncer.SinceSeen(c.m, c.force)
		if msg != c.msg || silent != c.silent {
			t.Errorf("%s: got %q after %v, want %q after %v", c.name, msg, silent, c.msg, c.silent)
		}
	}
	// Two minutes later, the old home is silent for long enough.
	clock.Add(2 * time.Minute)
	if silent, msg := n.syncer.SinceSeen(fleet.GroupMember{Machine: "mbp", LastSeen: &seen}, false); msg != "" || silent != fleet.RecoverSilence+time.Minute {
		t.Fatalf("silent long enough: %v %q", silent, msg)
	}
}

func TestRecoverHomeNeedsTheRightFrom(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	a.net.Close()
	before := b.group(t)

	code, body := postRecover(t, b, "zz", true)
	var e homeRefusal
	if code != http.StatusConflict || json.Unmarshal(body, &e) != nil || e != (homeRefusal{Error: "a is the home, not zz.", Home: "a"}) {
		t.Fatalf("%d %s", code, body)
	}
	if g := b.group(t); g.Version != before.Version || !fleet.SameContent(g, before) {
		t.Fatalf("the roster changed: %+v", g)
	}
}

func TestRecoverHomeOnTheHomeRefuses(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	before := a.group(t)

	code, body := postRecover(t, a, "a", true)
	var e homeRefusal
	if code != http.StatusConflict || json.Unmarshal(body, &e) != nil ||
		e != (homeRefusal{Error: "a is the home. Run the command on a member that is not the home.", Home: "a"}) {
		t.Fatalf("%d %s", code, body)
	}
	if g := a.group(t); g.Version != before.Version || !fleet.SameContent(g, before) {
		t.Fatalf("the roster changed: %+v", g)
	}
}

func TestRecoverHomeWithCloudRefuses(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	g := b.group(t)
	g.Cloud, g.Version = &fleet.GroupCloud{Hub: "hub.example", Account: "acct"}, g.Version+1
	if _, err := b.store.Merge("a", g); err != nil {
		t.Fatal(err)
	}

	var e errorBody
	code, body := postRecover(t, b, "a", true)
	if code != http.StatusConflict || json.Unmarshal(body, &e) != nil || e.Error != "A group with a cloud recovers through the hub." {
		t.Fatalf("%d %s", code, body)
	}
	if g := b.group(t); g.Home != "a" {
		t.Fatalf("the home moved to %s", g.Home)
	}
}

func TestRecoverHomeMovesHome(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	a.net.Close()
	b.store.Seen("a")
	clock.Add(20 * time.Minute)
	rows := &fakeRows{}
	taker := &fakeTaker{offline: true}
	b.syncer.Rows = rows
	b.syncer.WithHomeTaker(taker)
	before := b.group(t)

	var out homeRecovery
	code, body := postRecover(t, b, "a", false)
	if code != http.StatusOK || json.Unmarshal(body, &out) != nil || out != (homeRecovery{OK: true, SilentSeconds: 1200}) {
		t.Fatalf("%d %s", code, body)
	}
	g := b.group(t)
	if g.Home != "b" || g.HomeEpoch != before.HomeEpoch+1 {
		t.Fatalf("%+v", g)
	}
	// The old home does not answer: the taker ran against it and went on in offline mode.
	if taker.calls != 1 || taker.base != "http://"+a.addr() || taker.token == "" {
		t.Fatalf("the taker: %+v", taker)
	}
	got := rows.all()
	if len(got) != 1 {
		t.Fatalf("%d rows", len(got))
	}
	d := got[0]
	var pl fleet.HomeRecoveredPayload
	_ = json.Unmarshal(d.Payload, &pl)
	id, _ := b.store.Info()
	if d.ID != fmt.Sprintf("group:%s:recovered:%d", id, clock.Now().UnixMilli()) || d.Kind != fleet.KindGroupHomeRecovered || !d.At.Equal(clock.Now()) ||
		pl != (fleet.HomeRecoveredPayload{From: "a", To: "b", SilentSeconds: 1200}) || d.Summary != "b is the home; a was offline for 20 min" ||
		d.ActorType != event.ActorHuman || d.Via != "cli" {
		t.Fatalf("%+v %s", d, d.Payload)
	}
}

// A required taker runs first. A copy that fails ends the move, and the old home releases what the copy stopped.
func TestMoveHomeWithTickets(t *testing.T) {
	for _, cloud := range []bool{false, true} {
		t.Run(fmt.Sprintf("cloud %t", cloud), func(t *testing.T) {
			clock := newClock()
			a, b := newNode(t, "a", clock), newNode(t, "b", clock)
			join(t, a, b)
			if cloud {
				for _, n := range []*node{a, b} {
					g := n.group(t)
					g.Cloud, g.Version = &fleet.GroupCloud{Hub: "hub.example", Account: "acct"}, g.Version+1
					if _, err := n.store.Merge("a", g); err != nil {
						t.Fatal(err)
					}
				}
			}
			old, taken, other := &ticketsTaker{}, &ticketsTaker{}, &fakeTaker{}
			a.syncer.WithRequiredTaker(old)
			b.syncer.WithRequiredTaker(taken).WithHomeTaker(other)

			taken.err = errors.New("disk full")
			if code, body := postHome(t, a, "b"); code != http.StatusBadGateway || a.group(t).Home != "a" || old.released != 1 {
				t.Fatalf("%d %s, released %d", code, body, old.released)
			}

			taken.err, taken.records = nil, 4
			code, body := postHome(t, a, "b")
			var out homeMove
			if code != http.StatusOK || json.Unmarshal(body, &out) != nil || out.Records != 4 || a.group(t).Home != "b" {
				t.Fatalf("%d %s", code, body)
			}
			// With a cloud, only the tickets move.
			if wantCalls := map[bool]int{false: 1, true: 0}[cloud]; taken.calls != 2 || other.calls != wantCalls || old.released != 1 {
				t.Errorf("%d calls of the taker, %d of the other, want %d, released %d", taken.calls, other.calls, wantCalls, old.released)
			}
		})
	}
}

func TestMoveHomeOldHomeSilent(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	b.syncer.WithRequiredTaker(&ticketsTaker{fakeTaker: fakeTaker{offline: true}})
	other := &fakeTaker{offline: true}
	b.syncer.WithHomeTaker(other)
	a.net.Close()
	b.store.Seen("a")
	clock.Add(20 * time.Minute)

	code, body := postRecover(t, b, "a", false)
	var e homeRefusal
	want := "a does not answer. The tickets of OverSire, if there are any, are only on that machine. Wait for it. " +
		"If a is lost, use --force and restore a backup of the tickets."
	if code != http.StatusConflict || json.Unmarshal(body, &e) != nil || e.Error != want || b.group(t).Home != "a" || other.calls != 0 {
		t.Fatalf("%d %s, home %s", code, body, b.group(t).Home)
	}
	code, body = postRecover(t, b, "a", true)
	if code != http.StatusOK || b.group(t).Home != "b" || other.calls != 1 {
		t.Fatalf("%d %s, home %s", code, body, b.group(t).Home)
	}
}
