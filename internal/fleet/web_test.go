package fleet_test

import (
	"context"
	"errors"
	"testing"

	"github.com/oversire/cli/internal/fleet"
	webserver "github.com/oversire/cli/internal/server"
)

type fakeSelf struct {
	p   webserver.Peer
	err error
}

func (f fakeSelf) Self(context.Context) (webserver.Peer, error) { return f.p, f.err }

func TestWebBase(t *testing.T) {
	host := func() (string, error) { return "MBP.local", nil }
	w := fleet.NewWebBase(fakeSelf{p: webserver.Peer{DNS: "mbp.tail8ed2.ts.net"}}, 7690, true, host)
	if w.Get() != "http://mbp:7690" {
		t.Fatalf("before the first read: %s", w.Get())
	}
	w.Refresh(context.Background())
	if w.Get() != "http://mbp.tail8ed2.ts.net:7690" {
		t.Fatalf("tailnet: %s", w.Get())
	}
	w = fleet.NewWebBase(fakeSelf{err: errors.New("down")}, 7691, true, host)
	if w.Refresh(context.Background()); w.Get() != "http://mbp:7691" {
		t.Fatalf("down: %s", w.Get())
	}
	w = fleet.NewWebBase(fakeSelf{p: webserver.Peer{DNS: "mbp.tail8ed2.ts.net"}}, 7690, false, host)
	if w.Refresh(context.Background()); w.Get() != "http://127.0.0.1:7690" {
		t.Fatalf("no tailnet: %s", w.Get())
	}
}
