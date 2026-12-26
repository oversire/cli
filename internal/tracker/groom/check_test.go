package groom_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/oversire/cli/internal/session"
	"github.com/oversire/cli/internal/tracker/groom"
)

type fakeSessions struct {
	list []session.DaemonSession
	err  error
}

func (f fakeSessions) Sessions(context.Context) ([]session.DaemonSession, error) {
	return f.list, f.err
}

func TestCheckGroom(t *testing.T) {
	holder := session.DaemonSession{ID: "g1", Runtime: "oversire", Key: "groom:TREBI", HarnessSession: "h1", State: session.PhaseWorking}
	busy := []session.DaemonSession{
		{ID: "w1", Runtime: "orca", Key: "work:TREBI-3", State: session.PhaseWorking},
		{ID: "w2", Runtime: "orca", Cwd: filepath.FromSlash("/r/.wt/trebi-5/app"), State: session.PhaseWaiting},
		{ID: "w3", Runtime: "orca", Key: "work:OTHER-1", State: session.PhaseWorking},
	}
	g, err := groom.CheckGroom(context.Background(), fakeSessions{list: append([]session.DaemonSession{holder}, busy...)}, "TREBI", "s9")
	if err != nil || !g.Daemon || g.Holder == nil || g.Holder.ID != "g1" {
		t.Fatal(g, err)
	}
	if len(g.Busy) != 2 || g.Busy["TREBI-3"] == nil || g.Busy["TREBI-5"] == nil {
		t.Fatal(g.Busy)
	}
	if g, _ := groom.CheckGroom(context.Background(), fakeSessions{list: []session.DaemonSession{holder}}, "TREBI", "h1"); g.Holder != nil {
		t.Fatal("the session of the caller holds the key")
	}
	failed := holder
	failed.State = session.PhaseFailed
	if g, _ := groom.CheckGroom(context.Background(), fakeSessions{list: []session.DaemonSession{failed}}, "TREBI", "s9"); g.Holder != nil {
		t.Fatal("a failed session holds the key")
	}
}

func TestCheckGroomNoDaemon(t *testing.T) {
	g, err := groom.CheckGroom(context.Background(), fakeSessions{err: session.ErrNoDaemon}, "TREBI", "s9")
	if err != nil || g.Daemon {
		t.Fatal(g, err)
	}
}

func TestNormalProject(t *testing.T) {
	if p, err := groom.NormalProject(" trebi "); err != nil || p != "TREBI" {
		t.Fatal(p, err)
	}
	for _, bad := range []string{"", "9X", "A-1", "../x"} {
		if _, err := groom.NormalProject(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}
