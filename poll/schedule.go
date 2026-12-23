package poll

import (
	"errors"
	"math/rand/v2"
	"time"

	"github.com/oversire/cli/provider"
	"github.com/oversire/cli/wire"
)

type mode int

const (
	active mode = iota // a run is in progress, or a session waits
	normal             // activity in the last 24 hours
	quiet
	safety // the cloud reports the changes
)

var intervals = [...]time.Duration{active: 10 * time.Second, normal: 30 * time.Second, quiet: 5 * time.Minute, safety: 10 * time.Minute}

const (
	firstBackoff = 30 * time.Second
	maxBackoff   = 10 * time.Minute
	missingStop  = time.Hour
	limitJitter  = 15 * time.Second
	startSpread  = 20 * time.Second
)

// schedule is the pace of one feed or project.
type schedule struct {
	policy   provider.PollPolicy
	now      func() time.Time
	failures int
	wait     time.Duration // of the last answer: the least time until the next call
}

func newSchedule(p provider.PollPolicy, now func() time.Time) *schedule {
	return &schedule{policy: p, now: now}
}

func (s *schedule) succeeded(page provider.EventPage) {
	s.failures, s.wait = 0, page.RetryAfter
}

// failed grows no wait while the machine is offline: the network is the fault, not the vendor.
func (s *schedule) failed(err error, online bool) {
	if !online {
		return
	}
	var e *provider.Error
	switch {
	case errors.Is(err, provider.ErrRateLimited) && errors.As(err, &e) && e.RetryAfter > 0:
		// The random part keeps the feeds apart.
		s.failures, s.wait = 0, e.RetryAfter+rand.N(limitJitter)
	case errors.Is(err, provider.ErrNotFound), errors.Is(err, provider.ErrForbidden):
		s.failures, s.wait = 0, missingStop
	default:
		s.failures, s.wait = s.failures+1, 0
	}
}

func (s *schedule) next(m mode, budget *wire.CIBudget) time.Duration {
	now := s.now()
	if budget != nil && (budget.Limit <= 0 || !budget.ResetAt.After(now)) {
		budget = nil
	}
	if budget != nil && m == active && budget.Remaining < budget.Limit/10 {
		m = normal
	}
	d := max(intervals[m], s.policy.MinInterval, s.wait)
	if s.failures > 0 {
		d = max(d, min(maxBackoff, firstBackoff<<min(s.failures-1, 8)))
	}
	if budget != nil {
		untilReset, reserve := budget.ResetAt.Sub(now), budget.Limit/10
		if budget.Remaining > reserve {
			untilReset /= time.Duration(budget.Remaining - reserve)
		}
		d = max(d, untilReset)
	}
	return d
}

// spread is the start delay of feed i of n.
func spread(i, n int) time.Duration { return startSpread * time.Duration(i) / time.Duration(max(n, 1)) }
