// The named leases of the home daemon. The apps of the group ask the home for the
// automations lease, so one app runs the automatic actions (OVERSIRE-319).

package fleet

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"sync"
	"time"

	"github.com/oversire/cli/internal/core/store"
)

var leaseName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// LeaseBook holds one lease for each name. It saves to core.db, so a restart keeps the holder until Until.
// A released or expired lease stays in the book with its epoch, so the epoch never goes back.
type LeaseBook struct {
	docs  *store.Docs
	clock func() time.Time

	changing sync.Mutex // held for a whole change, with its write. A read never waits for it.
	mu       sync.Mutex
	byName   map[string]Lease // a change replaces the map

	// OnChange gets the lease after a new holder, a release, another Reads, and a renew of an ended lease.
	OnChange func(Lease)
}

// NewLeaseBook reads the book of db. A missing or bad document gives an empty book.
func NewLeaseBook(db *store.DB, clock func() time.Time) *LeaseBook {
	b := &LeaseBook{docs: db.Docs(leaseKind), clock: clock, byName: map[string]Lease{}}
	_, _ = b.docs.Get(context.Background(), leaseID, &b.byName) // a bad document is no book
	return b
}

// Acquire gives or renews the lease. ErrLeaseHeld comes with the current lease when another holder has it and r.Take is false.
// The route sets Take, so an app of the home machine replaces another holder. A renew by the holder keeps the epoch.
// A new holder increases it.
func (b *LeaseBook) Acquire(name string, r LeaseRequest) (Lease, error) {
	if err := check(name, r); err != nil {
		return Lease{}, err
	}
	b.changing.Lock()
	now := b.clock()
	cur, ok := b.Last(name)
	if ok && cur.Holder != r.Holder && now.Before(cur.Until) && !r.Take {
		b.changing.Unlock()
		return cur, ErrLeaseHeld
	}
	next := Lease{Name: name, Holder: r.Holder, HolderName: r.HolderName, Epoch: cur.Epoch, Until: now.Add(time.Duration(r.TTLSeconds) * time.Second).UTC(), Reads: r.Reads}
	moved := !ok || cur.Holder != r.Holder
	if moved {
		next.Epoch++
	}
	// The hand-over of the reads does not watch an ended lease, so its holder must show again.
	changed := moved || cur.Reads != r.Reads || !now.Before(cur.Until)
	err := b.set(next)
	b.changing.Unlock()
	if err != nil {
		return Lease{}, err
	}
	if changed {
		b.changed(next)
	}
	return next, nil
}

// Release ends the lease of holder at once. A lease that is free or expired gives no error.
func (b *LeaseBook) Release(name, holder string) error {
	b.changing.Lock()
	now := b.clock()
	cur, ok := b.Last(name)
	if !ok || !now.Before(cur.Until) {
		b.changing.Unlock()
		return nil
	}
	if cur.Holder != holder {
		b.changing.Unlock()
		return ErrNotHolder
	}
	cur.Until = now.UTC()
	err := b.set(cur)
	b.changing.Unlock()
	if err == nil {
		b.changed(cur)
	}
	return err
}

// Get gives the lease when a holder has it now.
func (b *LeaseBook) Get(name string) (Lease, bool) {
	l, ok := b.Last(name)
	return l, ok && b.clock().Before(l.Until)
}

// Last gives the stored lease, also after its end or its release.
func (b *LeaseBook) Last(name string) (Lease, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	l, ok := b.byName[name]
	return l, ok
}

// set writes the lease and then shows it, also after a failed write. The caller holds changing.
func (b *LeaseBook) set(l Lease) error {
	next := maps.Clone(b.byName)
	next[l.Name] = l
	err := b.docs.Put(context.Background(), leaseID, next)
	b.mu.Lock()
	b.byName = next
	b.mu.Unlock()
	return err
}

func (b *LeaseBook) changed(l Lease) {
	if b.OnChange != nil {
		b.OnChange(l)
	}
}

func check(name string, r LeaseRequest) error {
	switch {
	case !leaseName.MatchString(name):
		return fmt.Errorf("%w: name %q", ErrBadLease, name)
	case r.Holder == "" || len(r.Holder) > 200 || r.HolderName == "" || len(r.HolderName) > 200:
		return fmt.Errorf("%w: holder and holderName need 1 to 200 characters", ErrBadLease)
	case r.TTLSeconds < LeaseMinTTL || r.TTLSeconds > LeaseMaxTTL:
		return fmt.Errorf("%w: ttlSeconds must be %d to %d", ErrBadLease, LeaseMinTTL, LeaseMaxTTL)
	}
	return nil
}
