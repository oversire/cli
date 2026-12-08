//go:build !windows

package verify

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/oversire/cli/wire"
)

// Two daemons in one process, with real git and a real command.
// A run of the member goes to the home ledger. A heavy run goes to the other machine and the result comes back.
func TestEndToEndTwoDaemons(t *testing.T) {
	home, member := pair(t, Exec{})
	home.take.Store(true)
	src := repo(t)
	git(t, src, "remote", "add", "origin", "https://github.com/o/r.git")
	ctx := context.Background()
	wait := func(n *node, id string) wire.VerifyRun {
		t.Helper()
		r, err := n.b.Wait(ctx, id, 30*time.Second)
		if err != nil || !r.State.Done() {
			t.Fatalf("%v %+v", err, r)
		}
		return r
	}

	// A normal run goes to the home ledger.
	a := member.request(t, src, false, "sh", "-c", "echo local")
	r := wait(member, a.Run.ID)
	if r.State != wire.VerifyPassed || r.Machine != "mba" {
		t.Fatalf("%+v", r)
	}
	var onHome wire.VerifyRun
	for range 500 {
		if onHome, _ = home.ledger.Get(ctx, a.Run.ID); onHome.State == wire.VerifyPassed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if onHome.State != wire.VerifyPassed || onHome.Machine != "mba" || onHome.Repo != "o/r" {
		t.Fatalf("home: %+v", onHome)
	}
	// The same input on home gives the cached run.
	if c := home.request(t, src, false, "sh", "-c", "echo local"); c.Answer != wire.VerifyCached || c.Run.ID != a.Run.ID {
		t.Fatalf("%+v", c)
	}

	// A heavy run with an edit that is not committed goes to home, the other machine.
	write(t, src, "a.txt", "dirty\n")
	write(t, src, "new.txt", "fresh\n")
	h := member.request(t, src, true, "sh", "-c", `test "$(cat a.txt)" = dirty && test -f new.txt && echo remote-ok`)
	if h.Run.Machine != "mbp" || h.Run.Requester != "mba" {
		t.Fatalf("placed on %q for %q", h.Run.Machine, h.Run.Requester)
	}
	r = wait(member, h.Run.ID)
	if r.State != wire.VerifyPassed || r.Machine != "mbp" || r.Requester != "mba" || r.Reason != "" {
		t.Fatalf("%+v", r)
	}
	log, err := member.b.ReadLog(ctx, h.Run.ID, 0, 5*time.Second)
	if err != nil || !strings.Contains(log.Data, "remote-ok") {
		t.Fatalf("%v %+v", err, log)
	}
	// The ledger of home has the run once, as passed, on mbp.
	for range 500 {
		if onHome, _ = home.ledger.Get(ctx, h.Run.ID); onHome.State == wire.VerifyPassed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if onHome.State != wire.VerifyPassed || onHome.Machine != "mbp" || onHome.Requester != "mba" {
		t.Fatalf("home: %+v", onHome)
	}
	// The row of the end comes from the machine that ran the test.
	home.rows.mu.Lock()
	defer home.rows.mu.Unlock()
	if len(home.rows.runs) != 1 || home.rows.runs[0].ID != h.Run.ID || home.rows.runs[0].Requester != "mba" {
		t.Fatalf("home rows: %+v", home.rows.runs)
	}
	member.rows.mu.Lock()
	defer member.rows.mu.Unlock()
	for _, row := range member.rows.runs {
		if row.ID == h.Run.ID {
			t.Fatal("the requester wrote a row for a run it did not run")
		}
	}
}

// The place all sends a light run to the first machine of the order. The order with this machine first keeps it.
func TestPlaceAllSendsALightRun(t *testing.T) {
	home, member := pair(t, Exec{})
	home.take.Store(true)
	src := repo(t)
	git(t, src, "remote", "add", "origin", "https://github.com/o/r.git")
	ctx := context.Background()
	set := func(order ...string) {
		t.Helper()
		if _, err := home.ledger.SetPlacement(ctx, wire.VerifyPlacement{Order: order, Place: wire.VerifyPlaceAll}, "mbp", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	set("mbp", "mba")
	a := member.request(t, src, false, "sh", "-c", "echo light")
	if a.Run.Machine != "mbp" || a.Run.Requester != "mba" {
		t.Fatalf("placed on %q for %q", a.Run.Machine, a.Run.Requester)
	}
	r, err := member.b.Wait(ctx, a.Run.ID, 30*time.Second)
	if err != nil || r.State != wire.VerifyPassed || r.Machine != "mbp" || r.Reason != "" {
		t.Fatalf("%v %+v", err, r)
	}

	set("mba", "mbp")
	write(t, src, "b.txt", "other\n")
	a = member.request(t, src, false, "sh", "-c", "echo light again")
	if a.Run.Machine != "mba" || a.Run.Reason != "" {
		t.Fatalf("stays on mba: %q %q", a.Run.Machine, a.Run.Reason)
	}
	if r, err = member.b.Wait(ctx, a.Run.ID, 30*time.Second); err != nil || r.State != wire.VerifyPassed || r.Machine != "mba" {
		t.Fatalf("%v %+v", err, r)
	}
}
