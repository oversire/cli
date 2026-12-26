package alerts

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/event"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/session"
)

type localBook []session.DaemonSession

func (l localBook) All() []session.DaemonSession { return l }

// fakeGroup is the group store: self, the home and the bases of the members.
type fakeGroup struct {
	self, home string
	bases      map[string]string
}

func (g *fakeGroup) MemberEndpoint(m string) (string, string, bool) {
	b, ok := g.bases[m]
	return b, "member-token", ok
}
func (g *fakeGroup) Self() fleet.GroupMember { return fleet.GroupMember{Machine: g.self} }
func (g *fakeGroup) Info() (id, home string) { return "g1", g.home }

// member is the list of the sessions of mini. An error makes it unreachable.
type member struct {
	sessions []session.DaemonSession
	err      error
}

func (m *member) list(_ context.Context, base, token string) ([]session.DaemonSession, error) {
	if base != "http://mini" || token != "member-token" {
		return nil, errors.New("wrong member call")
	}
	return m.sessions, m.err
}

func TestCheckerFindsAGoneSession(t *testing.T) {
	mini := &member{sessions: []session.DaemonSession{{ID: "x1", Key: "work:OVERSIRE-835"}, {ID: "x2"}}}
	g := &fakeGroup{self: "mbp", bases: map[string]string{"mini": "http://mini"}}
	c := NewChecker(localBook{{ID: "l1"}}, g, mini.list, clock)
	b := NewBook(clock)
	b.Apply([]event.Record{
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
	if ended := b.TakeEnded(); len(ended) != 1 || ended[0].ID != "hook:gone" || ended[0].End != session.EndGone {
		t.Fatalf("ended %+v", ended)
	}
}

func TestCheckerKeepsWaitsOfAnUnreachableMember(t *testing.T) {
	mini := &member{sessions: []session.DaemonSession{{ID: "x1"}}}
	g := &fakeGroup{self: "mbp", bases: map[string]string{"mini": "http://mini"}}
	now := t0
	c := NewChecker(localBook{}, g, mini.list, func() time.Time { return now })
	if got := c.Check(context.Background(), []string{"mini"})["mini"]; !got.Reachable {
		t.Fatalf("first check %+v", got)
	}
	mini.err = errors.New("connection refused")
	now = now.Add(5 * time.Minute)
	got := c.Check(context.Background(), []string{"mini", "mba"})
	if m := got["mini"]; m.Reachable || m.Alive != nil || !m.At.Equal(t0) {
		t.Fatalf("mini %+v", m)
	}
	if m := got["mba"]; m.Reachable || !m.At.IsZero() {
		t.Fatalf("an unknown machine %+v", m)
	}
}
