package fleet_test

import (
	"errors"
	"testing"
	"time"

	"github.com/oversire/cli/internal/core/store"
	"github.com/oversire/cli/internal/fleet"
	"github.com/oversire/cli/internal/fleet/fleettest"
)

type leaseClock struct{ now time.Time }

func (c *leaseClock) Now() time.Time      { return c.now }
func (c *leaseClock) add(d time.Duration) { c.now = c.now.Add(d) }
func req(holder string, take bool) fleet.LeaseRequest {
	return fleet.LeaseRequest{Holder: holder, HolderName: "m-" + holder, TTLSeconds: 90, Take: take}
}

func newBook(t *testing.T) (*fleet.LeaseBook, *leaseClock, *store.DB) {
	t.Helper()
	c := &leaseClock{now: time.Date(2026, 10, 24, 22, 0, 0, 0, time.UTC)}
	db := fleettest.DB(t, t.TempDir())
	return fleet.NewLeaseBook(db, c.Now), c, db
}

func TestAcquireRenewAndHeld(t *testing.T) {
	b, c, _ := newBook(t)
	var changes []fleet.Lease
	b.OnChange = func(l fleet.Lease) { changes = append(changes, l) }

	l, err := b.Acquire("automations", req("a", false))
	if err != nil || l.Holder != "a" || l.Epoch != 1 || !l.Until.Equal(c.now.Add(90*time.Second)) {
		t.Fatalf("acquire: %+v %v", l, err)
	}
	c.add(30 * time.Second)
	if l, err = b.Acquire("automations", req("a", false)); err != nil || l.Epoch != 1 || !l.Until.Equal(c.now.Add(90*time.Second)) {
		t.Fatalf("renew: %+v %v", l, err)
	}
	if l, err = b.Acquire("automations", req("b", false)); !errors.Is(err, fleet.ErrLeaseHeld) || l.Holder != "a" {
		t.Fatalf("other holder: %+v %v", l, err)
	}
	if len(changes) != 1 {
		t.Fatalf("a renew must not notify: %d changes", len(changes))
	}
}

func TestExpiryAndTake(t *testing.T) {
	b, c, _ := newBook(t)
	_, _ = b.Acquire("automations", req("a", false))
	c.add(91 * time.Second)
	if _, ok := b.Get("automations"); ok {
		t.Fatal("an expired lease has no holder")
	}
	l, err := b.Acquire("automations", req("b", false))
	if err != nil || l.Holder != "b" || l.Epoch != 2 {
		t.Fatalf("after until: %+v %v", l, err)
	}
	if l, err = b.Acquire("automations", req("a", true)); err != nil || l.Holder != "a" || l.Epoch != 3 {
		t.Fatalf("take: %+v %v", l, err)
	}
}

func TestRelease(t *testing.T) {
	b, c, _ := newBook(t)
	_, _ = b.Acquire("automations", req("a", false))
	if err := b.Release("automations", "b"); !errors.Is(err, fleet.ErrNotHolder) {
		t.Fatalf("release by another holder: %v", err)
	}
	if err := b.Release("automations", "a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.Get("automations"); ok {
		t.Fatal("a released lease has no holder")
	}
	c.add(time.Second)
	if l, err := b.Acquire("automations", req("b", false)); err != nil || l.Epoch != 2 {
		t.Fatalf("the epoch must not go back after a release: %+v %v", l, err)
	}
	if err := b.Release("other", "x"); err != nil {
		t.Fatalf("a free lease: %v", err)
	}
}

func TestRestartKeepsHolder(t *testing.T) {
	b, c, db := newBook(t)
	_, _ = b.Acquire("automations", req("a", false))
	again := fleet.NewLeaseBook(db, c.Now)
	l, ok := again.Get("automations")
	if !ok || l.Holder != "a" || l.Epoch != 1 {
		t.Fatalf("after restart: %+v %v", l, ok)
	}
	if _, err := again.Acquire("automations", req("b", false)); !errors.Is(err, fleet.ErrLeaseHeld) {
		t.Fatalf("after restart another holder: %v", err)
	}
}

func TestBadRequests(t *testing.T) {
	b, _, _ := newBook(t)
	for _, tc := range []struct {
		name string
		r    fleet.LeaseRequest
	}{
		{"Automations", req("a", false)},
		{"automations", fleet.LeaseRequest{HolderName: "x", TTLSeconds: 90}},
		{"automations", fleet.LeaseRequest{Holder: "a", HolderName: "x", TTLSeconds: 10}},
		{"automations", fleet.LeaseRequest{Holder: "a", HolderName: "x", TTLSeconds: 601}},
	} {
		if _, err := b.Acquire(tc.name, tc.r); !errors.Is(err, fleet.ErrBadLease) {
			t.Errorf("%s %+v: %v", tc.name, tc.r, err)
		}
	}
}

func TestAcquireReads(t *testing.T) {
	daemon := func(r fleet.LeaseRequest) fleet.LeaseRequest { r.Reads = fleet.ReadsDaemon; return r }
	for _, c := range []struct {
		name  string
		next  fleet.LeaseRequest
		after time.Duration
		calls int // of OnChange, for the second acquire
		reads string
	}{
		{"the same value", daemon(req("a", false)), time.Second, 0, fleet.ReadsDaemon},
		{"another value", req("a", false), time.Second, 1, ""},
		{"a renew after the end", daemon(req("a", false)), 2 * time.Minute, 1, fleet.ReadsDaemon},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, clk, db := newBook(t)
			first, err := b.Acquire("automations", daemon(req("a", false)))
			if err != nil || first.Reads != fleet.ReadsDaemon {
				t.Fatalf("%+v %v", first, err)
			}
			calls := 0
			b.OnChange = func(fleet.Lease) { calls++ }
			clk.add(c.after)
			l, err := b.Acquire("automations", c.next)
			if err != nil || l.Reads != c.reads || l.Epoch != first.Epoch || calls != c.calls {
				t.Fatalf("%+v %v, %d calls", l, err, calls)
			}
			if again, ok := fleet.NewLeaseBook(db, clk.Now).Last("automations"); !ok || again.Reads != c.reads {
				t.Fatalf("after a load: %+v", again)
			}
		})
	}
	t.Run("Last after the end and after a release", func(t *testing.T) {
		b, clk, _ := newBook(t)
		if _, ok := b.Last("automations"); ok {
			t.Fatal("no lease yet")
		}
		for name, end := range map[string]func(){
			"ended":    func() { clk.add(2 * time.Minute) },
			"released": func() { _ = b.Release("automations", "a") },
		} {
			_, _ = b.Acquire("automations", daemon(req("a", false)))
			end()
			_, held := b.Get("automations")
			if l, ok := b.Last("automations"); held || !ok || l.Reads != fleet.ReadsDaemon {
				t.Fatalf("%s: %+v %v %v", name, l, ok, held)
			}
		}
	})
}
