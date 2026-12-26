package alerts

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	webserver "github.com/oversire/cli/internal/server"
	"github.com/oversire/cli/wire"
)

type localBook []wire.DaemonSession

func (l localBook) All() []wire.DaemonSession { return l }

// fakeGroup is the group store: self, the home and the bases of the members.
type fakeGroup struct {
	self, home string
	bases      map[string]string
}

func (g *fakeGroup) MemberEndpoint(m string) (string, string, bool) {
	b, ok := g.bases[m]
	return b, "member-token", ok
}
func (g *fakeGroup) Self() wire.GroupMember  { return wire.GroupMember{Machine: g.self} }
func (g *fakeGroup) Info() (id, home string) { return "g1", g.home }

func member(t *testing.T, list ...wire.DaemonSession) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" || r.Header.Get("Authorization") != "Bearer member-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(wire.DaemonSessionsPage{Sessions: list})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCheckerFindsAGoneSession(t *testing.T) {
	srv := member(t, wire.DaemonSession{ID: "x1", Key: "work:OVERSIRE-835"}, wire.DaemonSession{ID: "x2"})
	g := &fakeGroup{self: "mbp", bases: map[string]string{"mini": srv.URL}}
	c := NewChecker(localBook{{ID: "l1"}}, g, webserver.MemberSessions, clock)
	b := NewBook(clock)
	b.Apply([]wire.Event{
		startRow("hook:keyed", "mini", "work:OVERSIRE-835", 0, `{"reason":"permission"}`),
		startRow("hook:byid", "mini", "x2", 0, `{"reason":"permission"}`),
		startRow("hook:gone", "mini", "x9", 0, `{"reason":"permission"}`),
		startRow("hook:local", "mbp", "l1", 0, `{"reason":"plan"}`),
	})
	got := c.Check(context.Background(), []string{"mini", "mbp"})
	for m, mc := range got {
		if !mc.Reachable || !mc.At.Equal(clock()) {
			t.Fatalf("%s: %+v", m, mc)
		}
		b.Gone(m, func(s string) bool { return mc.Alive[s] })
	}
	if open := b.Open(); len(open) != 3 {
		t.Fatalf("open %+v", open)
	}
	if ended := b.TakeEnded(); len(ended) != 1 || ended[0].ID != "hook:gone" || ended[0].End != wire.EndGone {
		t.Fatalf("ended %+v", ended)
	}
}

func TestCheckerKeepsWaitsOfAnUnreachableMember(t *testing.T) {
	srv := member(t, wire.DaemonSession{ID: "x1"})
	g := &fakeGroup{self: "mbp", bases: map[string]string{"mini": srv.URL}}
	now := t0
	c := NewChecker(localBook{}, g, webserver.MemberSessions, func() time.Time { return now })
	if got := c.Check(context.Background(), []string{"mini"})["mini"]; !got.Reachable {
		t.Fatalf("first check %+v", got)
	}
	srv.Close()
	now = now.Add(5 * time.Minute)
	got := c.Check(context.Background(), []string{"mini", "mba"})
	if m := got["mini"]; m.Reachable || m.Alive != nil || !m.At.Equal(t0) {
		t.Fatalf("mini %+v", m)
	}
	if m := got["mba"]; m.Reachable || !m.At.IsZero() {
		t.Fatalf("an unknown machine %+v", m)
	}
}
