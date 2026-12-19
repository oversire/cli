package group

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
	"testing"
	"time"

	"github.com/oversire/cli/server"
	"github.com/oversire/cli/wire"
)

// fakeTaker records the calls of POST /v1/group/take-home.
type fakeTaker struct {
	base, token string
	records     int
	offline     bool
	err         error
	calls       int
}

func (f *fakeTaker) TakeHome(_ context.Context, base, token string) (int, bool, error) {
	f.calls++
	f.base, f.token = base, token
	return f.records, f.offline, f.err
}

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
	if g := b.group(t); g.Version != before.Version || !sameContent(g, before) || a.group(t).Home != "a" || taker.calls != 0 {
		t.Fatalf("the roster changed: v%d to v%d, home a %s, taker %+v", before.Version, g.Version, a.group(t).Home, taker)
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

// A daemon before OVERSIRE-1022 answers whoami, but it has no POST /v1/group/take-home.
func TestMoveHomeStopsAtAnOldDaemon(t *testing.T) {
	clock := newClock()
	a, b := newNode(t, "a", clock), newNode(t, "b", clock)
	join(t, a, b)
	id, home := b.store.Info()
	addr := b.net.Listener.Addr().String()
	b.net.Close()
	old := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/whoami" {
			server.WriteJSON(w, http.StatusOK, wire.DaemonInfo{Machine: "b", Group: id, Home: home})
			return
		}
		http.NotFound(w, r)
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
	if code != http.StatusBadGateway || json.Unmarshal(body, &e) != nil || e.Error != "b runs an old oversire. Update it, then make it the home." || a.group(t).Home != "a" {
		t.Fatalf("%d %s: %s", code, body, a.group(t).Home)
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
	var pl homeMovedPayload
	_ = json.Unmarshal(d.Payload, &pl)
	if d.ID != fmt.Sprintf("group:%s:home:%d", id, clock.Now().UnixMilli()) || d.Kind != wire.KindGroupHomeChanged || !d.At.Equal(clock.Now()) ||
		pl != (homeMovedPayload{From: "a", To: "b", Records: 3}) || d.Summary != "Home moved from a to b: 3 records moved" ||
		d.ActorType != wire.ActorHuman || d.Via != "cli" {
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
