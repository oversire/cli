package ci

import (
	"context"
	"time"

	"github.com/oversire/cli/internal/core/app"
	"github.com/oversire/cli/wire"
)

// waiter is one call of Await.
type waiter struct {
	x        *Index
	q        WaitQuery
	repo     string
	ref      Ref
	settleAt time.Time
}

// Await holds the call until the rollup of q differs from q.Since, is done, or q.Timeout ends. It holds no lock while
// it waits. It gives false when ctx ends first.
func (x *Index) Await(ctx context.Context, q WaitQuery) (wire.CIRollup, bool, error) {
	var none wire.CIRollup
	ref, err := ParseRef(q.Ref)
	if err != nil {
		return none, false, invalid("Give the ref.")
	}
	st, err := x.Repo(q.Repo)
	if err != nil {
		return none, false, err
	}
	w := &waiter{x: x, q: q, repo: st.Repo, ref: ref, settleAt: q.Started.Add(q.Settle)}
	deadline := time.NewTimer(q.Timeout)
	defer deadline.Stop()
	for {
		changed := x.Changed()
		roll, err := w.look()
		if err != nil {
			return none, false, err
		}
		if roll.Rev != q.Since || roll.Done {
			return roll, true, nil
		}
		var settled <-chan time.Time
		if roll.State == wire.CINone {
			timer := time.NewTimer(w.settleAt.Sub(x.now()) + time.Millisecond)
			defer timer.Stop()
			settled = timer.C
		}
		select {
		case <-changed:
		case <-settled:
		case <-deadline.C:
			return roll, true, nil
		case <-ctx.Done():
			return none, false, nil
		}
	}
}

// look gives the rollup as the wait sees it now.
func (w *waiter) look() (wire.CIRollup, error) {
	x := w.x
	t, err := x.Resolve(w.repo, w.ref)
	// The app can poll a new run or PR after the wait starts. Until the settle time ends, it counts as no runs.
	if app.NotFound.Of(err) && x.now().Before(w.settleAt) {
		t, err = Target{}, nil
	}
	if err != nil {
		return wire.CIRollup{}, err
	}
	roll, err := x.Rollup(w.repo, t, w.q.Workflows)
	if err != nil {
		return wire.CIRollup{}, err
	}
	roll.Ref = w.q.Ref
	if roll.State == wire.CINone && x.now().After(w.settleAt) || endsEarly(roll, w.q.Until) {
		roll.Done = true
	}
	return roll, nil
}
